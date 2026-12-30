#!/usr/bin/env python3
"""
Garmin Connect GPX fetcher for water sport activities.

Usage:
    python garmin_fetch.py list [--days N | --start YYYY-MM-DD [--end YYYY-MM-DD]]
    python garmin_fetch.py fetch <activity_id> [--output DIR]
    python garmin_fetch.py fetch-all [--days N] [--output DIR]
    python garmin_fetch.py validate

Environment variables:
    GARMIN_EMAIL - Garmin Connect email
    GARMIN_PASSWORD - Garmin Connect password

Or use 1Password references in config.json.

Credentials may also be supplied via stdin as a single JSON line:
    {"email": "...", "password": "...", "tokenstore": "..."}
"""

import argparse
import json
import os
import re
import sys
from datetime import datetime, timedelta
from pathlib import Path

# garminconnect is imported lazily inside the functions that need it,
# not at module load. This keeps the pure-Python filter helpers
# (is_water_sport, name_matches_water_sport, WATER_SPORT_NAME_PATTERN)
# importable from tests without requiring garminconnect to be installed
# in the test environment.
def _import_garmin():
    try:
        from garminconnect import (
            Garmin,
            GarminConnectAuthenticationError,
        )
        return Garmin, GarminConnectAuthenticationError
    except ImportError:
        print("Error: garminconnect not installed. Run: pip install garminconnect", file=sys.stderr)
        sys.exit(1)


def get_credentials_from_stdin():
    """Try to read credentials from stdin JSON.

    Returns (email, password, tokenstore) if stdin is piped and contains valid
    JSON, otherwise returns (None, None, None).
    """
    if sys.stdin.isatty():
        return None, None, None
    try:
        line = sys.stdin.readline().strip()
        if not line:
            return None, None, None
        data = json.loads(line)
        return data.get("email"), data.get("password"), data.get("tokenstore")
    except (json.JSONDecodeError, IOError):
        return None, None, None


# Stable parent type ID for Garmin's "water_sports" category. All water sport
# subtypes (kayaking_v2, paddling_v2, rowing_v2, etc.) share this parent,
# making it resilient to typeKey renames like kayaking → kayaking_v2.
WATER_SPORTS_PARENT_TYPE_ID = 228

# Generic-fitness parent ID. Used as the gating filter for the opt-in
# name-fallback: we only accept name-matched activities if Garmin filed
# them here, never if they were tagged with a specific non-water-sport
# parent (cycling=17 too? Actually parent 17 covers nearly everything
# generic — see comment in name_matches_water_sport). The Venu-3
# "Sonstiges/Other" activity is the canonical case (type_id 4, parent 17).
GENERIC_FITNESS_PARENT_TYPE_ID = 17

# Legacy typeKeys filed under other parent IDs that we also want to capture.
LEGACY_WATER_SPORT_TYPES = {
    "kayaking",
    "paddling",
    "canoeing",
    "rowing",
    "stand_up_paddleboarding",
    "whitewater_rafting_kayaking",
}

# Case-insensitive patterns used by the opt-in name-fallback.
#
# Two matching styles, chosen per-keyword:
#
#   - SUP needs both leading and trailing word boundaries — "support" and
#     "supper" both begin with "sup" at a word start, so a leading \b
#     alone isn't enough. `\bsup\b` matches "SUP", "SUP-Workshop", "Stand
#     Up SUP" but not "support".
#
#   - The other keywords (kajak, kanu, paddel, paddl, rudern, rowing,
#     canoe, kayak) match as bare substrings on purpose: German speakers
#     write compound nouns without separators — "Doppelpaddel",
#     "Wildwasserkajak", "Seekajak", "Bootspaddel", "Drachenbootrudern" —
#     and the opt-in flag exists precisely to recover Venu-3-style
#     mis-tags from that audience. A leading \b would silently regress
#     those compounds. False positives from these short fragments inside
#     unrelated words are unlikely in activity names (Garmin's activity
#     names are short and mostly nouns) and are further gated by the
#     parent_type_id=17 guard in name_matches_water_sport.
#
# Compiled once at module import — re.search is cheap, but doing it per
# activity inside a hot loop is still wasteful if we're listing 365 days
# of activities.
WATER_SPORT_NAME_PATTERN = re.compile(
    r"\bsup\b"
    r"|stand[- ]?up[- ]?paddl"
    r"|kajak|kayak"
    r"|kanu|canoe"
    r"|paddel|paddl"
    r"|rudern|rowing",
    re.IGNORECASE,
)


def is_water_sport(activity):
    """Check if an activity is a water sport via parentTypeId or legacy typeKey."""
    parent_id = activity.get("activityType", {}).get("parentTypeId")
    if parent_id == WATER_SPORTS_PARENT_TYPE_ID:
        return True
    type_key = activity.get("activityType", {}).get("typeKey", "")
    return type_key in LEGACY_WATER_SPORT_TYPES


def name_matches_water_sport(activity, extra_keywords=()):
    """Return True if the activity's name contains a water-sport keyword
    AND it sits under the generic fitness parent (id 17). The parent guard
    prevents us from grabbing a "Paddel-Tennis" cycling activity by name.

    Two sources of keywords, both behind the same guard:

      - the built-in WATER_SPORT_NAME_PATTERN, where SUP is matched at
        word boundaries so "support" / "supper" don't match;
      - `extra_keywords`, the user's own words (users.name_keywords, passed
        as repeated --name-keyword flags). These are plain case-insensitive
        substrings by design — the user typed them, and German compounds
        ("Drachenboottraining") must still match — so a user keyword "sup"
        *would* match "Support". That is the user's call, not ours.
        internal/garmin/keywords.go:NameMatchesKeywords mirrors this rule."""
    parent_id = activity.get("activityType", {}).get("parentTypeId")
    if parent_id != GENERIC_FITNESS_PARENT_TYPE_ID:
        return False
    name = activity.get("activityName") or ""
    if not name:
        return False
    if WATER_SPORT_NAME_PATTERN.search(name) is not None:
        return True
    lowered = name.lower()
    return any(kw.strip() and kw.strip().lower() in lowered for kw in extra_keywords)


def load_config():
    """Load config from config.json if it exists."""
    config_paths = [
        Path("config.json"),
        Path.home() / ".config" / "efb-connector" / "config.json",
    ]

    for path in config_paths:
        if path.exists():
            with open(path) as f:
                return json.load(f)
    return {}


def get_credentials(config):
    """Get Garmin credentials from config, 1Password, or environment."""
    garmin_config = config.get("garmin", {})

    # Try 1Password first if configured
    op_config = garmin_config.get("onepassword", {})
    if op_config.get("account") and op_config.get("item"):
        import subprocess

        vault = op_config.get("vault", "Private")
        item = op_config["item"]
        account = op_config["account"]
        email_field = op_config.get("email_field", "username")
        password_field = op_config.get("password_field", "password")

        try:
            email_ref = f"op://{vault}/{item}/{email_field}"
            password_ref = f"op://{vault}/{item}/{password_field}"

            email = subprocess.check_output(
                ["op", "read", email_ref, "--account", account],
                text=True
            ).strip()

            password = subprocess.check_output(
                ["op", "read", password_ref, "--account", account],
                text=True
            ).strip()

            if email and password:
                return email, password
        except (subprocess.CalledProcessError, FileNotFoundError):
            pass

    # Fall back to environment variables
    email = os.environ.get("GARMIN_EMAIL", "")
    password = os.environ.get("GARMIN_PASSWORD", "")

    if not email or not password:
        print("Error: Garmin credentials not found.", file=sys.stderr)
        print("Set GARMIN_EMAIL and GARMIN_PASSWORD environment variables,", file=sys.stderr)
        print("or configure 1Password in config.json", file=sys.stderr)
        sys.exit(1)

    return email, password


def get_tokenstore_path():
    """Get tokenstore path, using sensible defaults for local vs container."""
    # Explicit override via environment
    if tokenstore := os.environ.get("GARMIN_TOKENSTORE"):
        return tokenstore

    # In Docker/Fly.io, /data is the mounted volume
    if Path("/data").exists():
        return "/data/garmin_tokens"

    # Local development: use XDG config directory
    return str(Path.home() / ".config" / "efb-connector" / "garmin_tokens")


def _is_optional_profile_error(exc):
    """True if exc is a non-fatal post-authentication metadata failure.

    After token auth succeeds, garminconnect's login() fetches the social
    profile (display name) and user settings (unit system) — neither of which
    efb-connector uses for listing or uploading activities. For some accounts
    those endpoints fail persistently, and they are occasionally flaky for
    everyone; the library turns that into a fatal GarminConnectAuthenticationError
    that would otherwise block every sync.

    Note this predicate only classifies the message. Deciding whether to
    swallow also needs _is_transient_profile_failure, and the MFA path needs
    _install_profile_tolerance explicitly -- since garminconnect 0.3.5,
    resume_login() runs these fetches too and lets failures propagate, so
    return_on_mfa=True no longer returns before they happen.

    Genuine auth failures (401/MFA/rate-limit) carry different messages and are
    not matched, so they still propagate.
    """
    msg = str(exc).lower()
    return any(
        marker in msg
        for marker in (
            "social profile",
            "invalid profile data",
            "user settings",
        )
    )


# We swallow a profile/settings failure only when we can positively identify it
# as transient. Defaulting the unknown case to "swallow" would silently defeat
# garminconnect's poisoned-cache recovery: upstream raises a *cause-less*
# "Invalid profile data found" when the endpoint answers three times with a
# non-dict body, which is exactly what a session the API tier no longer accepts
# looks like -- and that one genuinely wants a re-login.

# garminconnect's connectapi() raises GarminConnectConnectionError("API Error
# <status> ...") for any >=400 response, and _load_profile_and_settings()
# re-raises it via `raise ... from e`, so the status survives on __cause__.
_API_ERROR_STATUS_RE = re.compile(r"API Error (\d{3})")


def _exception_chain(exc):
    """Yield exc and everything on its __cause__/__context__ chain, stopping
    if the chain loops back on itself."""
    seen = set()
    current = exc
    while current is not None and id(current) not in seen:
        seen.add(id(current))
        yield current
        current = current.__cause__ or current.__context__


def _profile_error_status(exc):
    """Best-effort HTTP status behind a profile/settings failure.

    Walks the __cause__/__context__ chain looking for garminconnect's
    "API Error <status>" marker. Returns None when no status can be recovered
    (e.g. the endpoint returned a non-dict rather than an HTTP error).
    """
    for current in _exception_chain(exc):
        match = _API_ERROR_STATUS_RE.search(str(current))
        if match:
            return int(match.group(1))
    return None


def _is_transient_profile_failure(exc):
    """True when a profile/settings failure is a blip on an endpoint we never
    read, rather than a signal that the cached token is dead.

    Transient: 429 and 5xx from the API, plus status-less transport errors
    (connection reset, read timeout) -- those carry a __cause__ but no
    "API Error NNN" marker.

    Not transient, so garminconnect's discard-and-re-login runs: 401/403, any
    other 4xx, and the cause-less "Invalid profile data found" / "Invalid user
    settings found" that upstream raises when the endpoint returns a non-dict
    three times.
    """
    status = _profile_error_status(exc)
    if status is not None:
        return status == 429 or 500 <= status <= 599
    return (exc.__cause__ or exc.__context__) is not None


def _profile_failure_label(exc):
    """Human-readable cause for the tolerated-failure warning.

    Deliberately free of bare HTTP status digits: classifyError() in
    internal/garmin/python.go keyword-matches the whole stderr blob and checks
    "429" *before* its authentication branch, so printing the raw number here
    would make a later genuine auth failure surface to the user as "Garmin
    temporarily unavailable" instead of "re-enter your credentials".
    """
    status = _profile_error_status(exc)
    if status is None:
        return "transport-error"
    if status == 429:
        return "rate-limited"
    if 500 <= status <= 599:
        return "server-error"
    return f"http-{status // 100}xx"


# Printed when a cached token was refused and the fallback sign-in ran out of
# strategies. classifyError() in internal/garmin/python.go looks for this line,
# so the text must not contain any keyword it matches.
LOGIN_REJECTED_MARKER = (
    "LOGIN_REJECTED: cached token refused and fallback sign-in exhausted"
)


# Printed when a cached token was refused and Garmin then said outright that the
# password is wrong. classifyError() needs it only when an earlier strategy's
# 429 is in the same output and hides the refusal. Same rule as above: none of
# its keywords in this text.
LOGIN_REFUSED_MARKER = (
    "LOGIN_REFUSED: cached token refused and password not accepted"
)


def _password_refused(exc):
    """True when garminconnect stopped at a definite credential refusal."""
    return any(
        text in str(current).lower()
        for current in _exception_chain(exc)
        for text in ("invalid username or password",
                     "widget authentication failed")
    )


def _fallback_exhausted(exc):
    """True when garminconnect tried every login strategy and none worked.

    The library's outer exception can lose that text, so walk the
    __cause__/__context__ chain. "All login strategies rate limited" is a
    different message and deliberately does not count.
    """
    return any(
        "all login strategies exhausted" in str(current).lower()
        for current in _exception_chain(exc)
    )


class _ProfileState:
    """What the profile hook saw during a login."""

    token_rejected = False


def _install_profile_tolerance(client, auth_error_cls):
    """Make a transient profile/settings failure non-fatal *inside* login().

    garminconnect >= 0.3.5 catches GarminConnectAuthenticationError raised by
    Garmin._load_profile_and_settings() and treats it as "the cached token was
    rejected": it discards that token and runs a full SSO credential login.
    The check cannot tell a 429 or 500 on the profile endpoint from a genuinely
    dead token, so for accounts whose profile endpoint fails persistently (see
    _is_optional_profile_error) every sync would burn a full SSO login on a
    token that was perfectly good -- the exact traffic pattern that gets our
    egress IP rate-limited, and self-reinforcing when the trigger *is* a 429.

    So we swallow the transient cases before login() can react to them, and
    deliberately let 401/403 through: those mean the token really is dead, and
    garminconnect's re-login is the right response (it fixes the poisoned-cache
    footgun that motivated the feature upstream).

    Nothing here reads display_name or unit_system; efb-connector uses neither.
    Keep it that way: since 0.3.13, methods that need display_name re-fetch the
    profile via _load_social_profile() when it is unset -- outside this hook --
    and raise a "log in again" error that classifyError maps to neither auth
    nor unavailable.

    Returns a _ProfileState whose token_rejected turns True once a
    non-transient profile failure is let through to login().
    """
    state = _ProfileState()
    original = getattr(client, "_load_profile_and_settings", None)
    if original is None:
        # garminconnect < 0.3.5 fetched the profile inline with no interception,
        # so there was nothing to wrap. But this hooks a *private* method, and a
        # future bump that renames it would remove the protection with no other
        # signal -- so say so rather than failing open in silence.
        print(
            "Warning: garminconnect has no _load_profile_and_settings hook; "
            "transient profile failures may now cost a full SSO login",
            file=sys.stderr,
        )
        return state

    def tolerant():
        try:
            original()
        except auth_error_cls as e:
            if not _is_optional_profile_error(e):
                raise
            if not _is_transient_profile_failure(e):
                # Token may genuinely be dead: let garminconnect re-authenticate.
                state.token_rejected = True
                raise
            print(
                f"Warning: {e} ({_profile_failure_label(e)}); keeping cached "
                "token (profile/settings metadata is unused)",
                file=sys.stderr,
            )

    client._load_profile_and_settings = tolerant
    return state


def _login_tolerating_profile(client, tokenstore, auth_error_cls):
    """Run client.login(tokenstore=...), tolerating non-fatal post-auth
    metadata failures (see _is_optional_profile_error). Token authentication
    has already completed when those fire, so the client remains usable.

    Prints LOGIN_REJECTED_MARKER to stderr when login raises after the cached
    token was refused and the fallback sign-in ran out of strategies, or
    LOGIN_REFUSED_MARKER when Garmin refused the password outright."""
    state = _install_profile_tolerance(client, auth_error_cls)
    try:
        client.login(tokenstore=tokenstore)
    except Exception as e:
        # Checked before the class test below: an exhausted fallback surfaces
        # as different exception types depending on the last strategy's error.
        if state.token_rejected and _fallback_exhausted(e):
            print(LOGIN_REJECTED_MARKER, file=sys.stderr)
        elif state.token_rejected and _password_refused(e):
            print(LOGIN_REFUSED_MARKER, file=sys.stderr)
        if not (isinstance(e, auth_error_cls) and _is_optional_profile_error(e)):
            raise
        print(
            f"Warning: {e}; continuing (token auth succeeded, "
            "profile/settings metadata is unused)",
            file=sys.stderr,
        )


def connect_garmin(config):
    """Connect to Garmin and return client."""
    email, password, tokenstore = get_credentials_from_stdin()
    if not email or not password:
        email, password = get_credentials(config)
    if not tokenstore:
        tokenstore = get_tokenstore_path()

    Garmin, GarminConnectAuthenticationError = _import_garmin()
    try:
        Path(tokenstore).mkdir(parents=True, exist_ok=True)
        client = Garmin(email, password)
        _login_tolerating_profile(client, tokenstore, GarminConnectAuthenticationError)
        return client
    except Exception as e:
        print(f"Error connecting to Garmin: {e}", file=sys.stderr)
        sys.exit(1)


def list_activities(client, days=30, include_all=False, match_by_name=False,
                    name_keywords=(), start=None, end=None):
    """List activities from the last N days, or from `start` to `end`.

    `start`/`end` are inclusive YYYY-MM-DD dates; when `start` is given,
    `days` is ignored and `end` defaults to today. The sync engine always
    passes them: a custom range in the past must not be fetched as "the
    last N days", or none of it overlaps what was asked for.

    By default, returns only water-sport activities (passes `is_water_sport`).
    When include_all=True, returns every activity Garmin reports, useful
    for the operator-only `/internal/admin/users/{id}/garmin/activities-raw`
    endpoint that diagnoses "no imports" reports.

    When match_by_name=True (per-user opt-in via users.match_by_name),
    activities that fail `is_water_sport` are accepted if their name
    matches `name_matches_water_sport` (keyword-in-name AND parent_type_id
    == 17). `name_keywords` (users.name_keywords) extends the keyword set
    and has no effect unless match_by_name is on. include_all takes
    precedence over match_by_name.

    Emits a single-line `DIAGNOSTICS: {...}` envelope on stderr describing
    the raw pre-filter activity count and the set of typeKey values seen.
    The Go caller in internal/garmin/python.go scans for this marker; it is
    best-effort, so a missing/malformed line must not break the sync.
    """
    today = datetime.now().strftime("%Y-%m-%d")
    if start is None:
        start = (datetime.now() - timedelta(days=days)).strftime("%Y-%m-%d")
        end = today

    activities = client.get_activities_by_date(start, end or today)

    raw_type_keys = set()
    name_matched_count = 0
    out = []
    for activity in activities:
        atype = activity.get("activityType", {}) or {}
        if t := atype.get("typeKey"):
            raw_type_keys.add(t)
        if not include_all:
            if not is_water_sport(activity):
                if not (match_by_name and name_matches_water_sport(activity, name_keywords)):
                    continue
                name_matched_count += 1
        out.append({
            "id": activity["activityId"],
            "name": activity.get("activityName", "Unnamed"),
            "type": atype.get("typeKey", ""),
            "parent_type_id": atype.get("parentTypeId"),
            "date": activity.get("startTimeLocal", "")[:10],
            "start_time": activity.get("startTimeLocal", ""),
            "start_lat": activity.get("startLatitude", 0),
            "start_lng": activity.get("startLongitude", 0),
            "end_lat": activity.get("endLatitude", 0),
            "end_lng": activity.get("endLongitude", 0),
            "duration": activity.get("duration", 0),
            "distance": activity.get("distance", 0),
        })

    print(
        "DIAGNOSTICS: " + json.dumps({
            "raw_count": len(activities),
            "type_keys_seen": sorted(raw_type_keys),
            "name_matched_count": name_matched_count,
        }),
        file=sys.stderr,
    )

    return out


def fetch_gpx(client, activity_id, output_dir="."):
    """Fetch GPX file for an activity."""
    output_path = Path(output_dir)
    output_path.mkdir(parents=True, exist_ok=True)

    try:
        gpx_data = client.download_activity(activity_id, dl_fmt=client.ActivityDownloadFormat.GPX)

        filename = f"activity_{activity_id}.gpx"
        filepath = output_path / filename

        with open(filepath, "wb") as f:
            f.write(gpx_data)

        return str(filepath)
    except Exception as e:
        print(f"Error fetching GPX for activity {activity_id}: {e}", file=sys.stderr)
        return None


def validate_credentials(config):
    """Validate Garmin credentials and report the result as JSON.

    Exit codes:
        0 - credentials are valid
        1 - authentication failed
        2 - MFA / CAPTCHA required
    """
    email, password, tokenstore = get_credentials_from_stdin()
    if not email or not password:
        email, password = get_credentials(config)
    if not tokenstore:
        tokenstore = get_tokenstore_path()

    Garmin, GarminConnectAuthenticationError = _import_garmin()
    try:
        Path(tokenstore).mkdir(parents=True, exist_ok=True)
        client = Garmin(email, password)
        _login_tolerating_profile(client, tokenstore, GarminConnectAuthenticationError)
        print(json.dumps({"status": "ok"}))
        sys.exit(0)
    except GarminConnectAuthenticationError as e:
        msg = str(e)
        lower = msg.lower()
        if any(kw in lower for kw in ("mfa", "captcha", "two-factor", "2fa")):
            print(json.dumps({"status": "mfa_required", "message": msg}), file=sys.stderr)
            sys.exit(2)
        print(json.dumps({"status": "error", "message": msg}), file=sys.stderr)
        sys.exit(1)
    except Exception as e:
        msg = str(e)
        lower = msg.lower()
        if any(kw in lower for kw in ("mfa", "captcha", "two-factor", "2fa")):
            print(json.dumps({"status": "mfa_required", "message": msg}), file=sys.stderr)
            sys.exit(2)
        print(json.dumps({"status": "error", "message": msg}), file=sys.stderr)
        sys.exit(1)


def validate_mfa():
    """Interactive MFA-aware credential validation via stdin protocol.

    Reads credentials JSON from stdin line 1. If MFA is required, writes
    {"status": "needs_mfa"} to stdout and waits for a second stdin line
    containing {"mfa_code": "..."}.

    Exit codes:
        0 - credentials are valid (with or without MFA)
        1 - authentication failed
    """
    # Read credentials from stdin (always required for this subcommand).
    try:
        line = sys.stdin.readline().strip()
        if not line:
            print(json.dumps({"status": "error", "message": "No credentials on stdin"}))
            sys.exit(1)
        data = json.loads(line)
        email = data.get("email")
        password = data.get("password")
        tokenstore = data.get("tokenstore")
    except (json.JSONDecodeError, IOError) as e:
        print(json.dumps({"status": "error", "message": f"Invalid stdin JSON: {e}"}))
        sys.exit(1)

    if not email or not password:
        print(json.dumps({"status": "error", "message": "Email and password required"}))
        sys.exit(1)

    if not tokenstore:
        tokenstore = get_tokenstore_path()

    Garmin, GarminConnectAuthenticationError = _import_garmin()
    try:
        Path(tokenstore).mkdir(parents=True, exist_ok=True)
        client = Garmin(email, password, return_on_mfa=True)
        # Both login() and resume_login() below fetch the social profile and
        # user settings after auth succeeds. garminconnect 0.3.3 logged and
        # continued when that failed; 0.3.11 raises. Without this, a user whose
        # profile endpoint is flaky enters a *correct* MFA code, auth succeeds,
        # the profile fetch 429s -- and the exception skips the client.dump()
        # below, throwing away the freshly issued tokens. They could never
        # finish Garmin setup, and would be asked for a new MFA code every try.
        _install_profile_tolerance(client, GarminConnectAuthenticationError)
        mfa_status, _ = client.login(tokenstore=tokenstore)

        if mfa_status == "needs_mfa":
            # Signal MFA required and wait for code.
            print(json.dumps({"status": "needs_mfa"}), flush=True)

            # Read MFA code from stdin line 2.
            mfa_line = sys.stdin.readline().strip()
            if not mfa_line:
                print(json.dumps({"status": "error", "message": "No MFA code received"}))
                sys.exit(1)

            try:
                mfa_data = json.loads(mfa_line)
                mfa_code = mfa_data.get("mfa_code", "")
            except json.JSONDecodeError:
                print(json.dumps({"status": "error", "message": "Invalid MFA JSON"}))
                sys.exit(1)

            if not mfa_code:
                print(json.dumps({"status": "error", "message": "Empty MFA code"}))
                sys.exit(1)

            # Complete the MFA login.
            client.resume_login({}, mfa_code)

            # Persist tokens.
            tokenstore_path = str(Path(tokenstore).expanduser().resolve())
            client.client.dump(tokenstore_path)

            print(json.dumps({"status": "ok"}))
            sys.exit(0)

        # No MFA required — login succeeded directly.
        # Tokens are already dumped by Garmin.login() when tokenstore is set
        # and return_on_mfa is False, but with return_on_mfa=True the library
        # returns early. Dump tokens explicitly.
        tokenstore_path = str(Path(tokenstore).expanduser().resolve())
        client.client.dump(tokenstore_path)

        print(json.dumps({"status": "ok"}))
        sys.exit(0)

    except GarminConnectAuthenticationError as e:
        print(json.dumps({"status": "error", "message": str(e)}))
        sys.exit(1)
    except Exception as e:
        print(json.dumps({"status": "error", "message": str(e)}))
        sys.exit(1)


def _iso_date(value):
    """argparse type: validate a YYYY-MM-DD date, keep it as a string."""
    try:
        datetime.strptime(value, "%Y-%m-%d")
    except ValueError:
        raise argparse.ArgumentTypeError(f"not a YYYY-MM-DD date: {value!r}")
    return value


def main():
    parser = argparse.ArgumentParser(description="Fetch GPX files from Garmin Connect")
    subparsers = parser.add_subparsers(dest="command", help="Commands")

    # List command
    list_parser = subparsers.add_parser("list", help="List water sport activities")
    list_parser.add_argument("--days", type=int, default=30, help="Number of days to look back (default: 30)")
    list_parser.add_argument(
        "--start", type=_iso_date, metavar="YYYY-MM-DD",
        help="First day to list (inclusive); overrides --days",
    )
    list_parser.add_argument(
        "--end", type=_iso_date, metavar="YYYY-MM-DD",
        help="Last day to list (inclusive, default: today); only with --start",
    )
    list_parser.add_argument("--json", action="store_true", help="Output as JSON")
    list_parser.add_argument(
        "--no-filter", action="store_true",
        help="Return every activity (operator diagnostic mode, bypasses water-sport filter)",
    )
    list_parser.add_argument(
        "--match-by-name", action="store_true",
        help="Include activities whose name matches a water-sport keyword "
             "(opt-in fallback for watches that record kayak as Sonstiges/Other)",
    )
    list_parser.add_argument(
        "--name-keyword", action="append", dest="name_keywords", default=[],
        metavar="WORD",
        help="Additional user-defined keyword for --match-by-name (repeatable; "
             "case-insensitive substring of the activity name). Ignored without "
             "--match-by-name.",
    )

    # Fetch command
    fetch_parser = subparsers.add_parser("fetch", help="Fetch GPX for a specific activity")
    fetch_parser.add_argument("activity_id", type=int, help="Activity ID to fetch")
    fetch_parser.add_argument("--output", "-o", default=".", help="Output directory (default: current)")

    # Fetch-all command
    fetch_all_parser = subparsers.add_parser("fetch-all", help="Fetch GPX for all water sport activities")
    fetch_all_parser.add_argument("--days", type=int, default=30, help="Number of days to look back (default: 30)")
    fetch_all_parser.add_argument("--output", "-o", default=".", help="Output directory (default: current)")
    fetch_all_parser.add_argument("--json", action="store_true", help="Output results as JSON")

    # Validate command
    subparsers.add_parser("validate", help="Validate Garmin credentials")

    # Validate-MFA command (interactive stdin protocol)
    subparsers.add_parser("validate-mfa", help="Validate Garmin credentials with MFA support (interactive stdin)")

    args = parser.parse_args()

    if not args.command:
        parser.print_help()
        sys.exit(1)

    config = load_config()

    if args.command == "validate":
        validate_credentials(config)
        return

    if args.command == "validate-mfa":
        validate_mfa()
        return

    client = connect_garmin(config)

    if args.command == "list":
        activities = list_activities(
            client, args.days,
            include_all=args.no_filter,
            match_by_name=args.match_by_name,
            name_keywords=args.name_keywords,
            start=args.start,
            end=args.end,
        )

        if args.json:
            print(json.dumps(activities))
        else:
            if not activities:
                print(f"No water sport activities found in the last {args.days} days.")
            else:
                print(f"Water sport activities (last {args.days} days):")
                print("-" * 60)
                for act in activities:
                    duration_min = int(act["duration"] / 60) if act["duration"] else 0
                    distance_km = act["distance"] / 1000 if act["distance"] else 0
                    print(f"  {act['id']}: {act['date']} - {act['name']}")
                    print(f"           Type: {act['type']}, {duration_min} min, {distance_km:.1f} km")

    elif args.command == "fetch":
        filepath = fetch_gpx(client, args.activity_id, args.output)
        if filepath:
            print(filepath)
        else:
            sys.exit(1)

    elif args.command == "fetch-all":
        activities = list_activities(client, args.days)

        if not activities:
            if args.json:
                print(json.dumps([]))
            else:
                print(f"No water sport activities found in the last {args.days} days.")
            return

        results = []
        for act in activities:
            filepath = fetch_gpx(client, act["id"], args.output)
            if filepath:
                results.append({
                    "id": act["id"],
                    "name": act["name"],
                    "date": act["date"],
                    "file": filepath
                })
                if not args.json:
                    print(f"Downloaded: {filepath}")

        if args.json:
            print(json.dumps(results))


if __name__ == "__main__":
    main()
