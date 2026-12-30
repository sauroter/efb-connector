package i18n

// En contains all English translations.
var En = map[string]string{
	// ── Navigation ──
	"nav.brand":        "EFB Connector",
	"nav.dashboard":    "Dashboard",
	"nav.settings":     "Settings",
	"nav.sync_history": "Sync History",
	"nav.logout":       "Logout",
	"nav.sign_in":      "Sign in",

	// ── Footer ──
	"footer.impressum": "Impressum",
	"footer.privacy":   "Privacy Policy",

	// ── Landing page ──
	"landing.title":              "EFB Connector — Sync Garmin to Kanu-EFB",
	"landing.meta_description":   "Automatically sync your Garmin paddling activities to Kanu-EFB. Auto-create trip entries with river data. Free, secure, no password required.",
	"landing.hero_title":         "Sync your Garmin paddling activities to Kanu-EFB — automatically",
	"landing.hero_subtitle":      "EFB Connector downloads your paddling activities from Garmin Connect, uploads them to Kanu-EFB, and creates logbook entries with river data — every day, hands-free.",
	"landing.cta":                "Get started — it's free",
	"landing.feat_sync_title":    "Automatic daily sync",
	"landing.feat_sync_desc":     "Activities are synced from Garmin Connect to Kanu-EFB every day at ~00:00 UTC. No manual uploads needed.",
	"landing.feat_trips_title":   "Trip logbook entries",
	"landing.feat_trips_desc":    "Automatically create Fahrten (logbook entries) in Kanu-EFB from your synced tracks, with start and end times pre-filled.",
	"landing.feat_enrich_title":  "River data enrichment",
	"landing.feat_enrich_desc":   "Trip entries are enriched with river section name, difficulty grade, and current gauge readings from Rivermap.",
	"landing.feat_auth_title":    "Passwordless sign-in",
	"landing.feat_auth_desc":     "No password to create or remember. Sign in with a magic link sent to your email address.",
	"landing.feat_mfa_title":     "Garmin MFA support *",
	"landing.feat_mfa_desc":      "Have two-factor authentication enabled on Garmin? No problem — enter your verification code during setup and you're connected.",
	"landing.feat_encrypt_title": "Encrypted credentials",
	"landing.feat_encrypt_desc":  "Your Garmin and EFB credentials are encrypted at rest using AES-256-GCM. You can remove them at any time.",
	"landing.feat_manual_title":  "Manual sync & history",
	"landing.feat_manual_desc":   "Trigger a sync on demand, sync a custom date range, and review your full sync history with detailed status.",
	"landing.activities_title":   "Supported activities",
	"landing.activities_desc":    "EFB Connector syncs these Garmin activity types:",
	"landing.activity_kayaking":  "Kayaking",
	"landing.activity_canoeing":  "Canoeing",
	"landing.activity_sup":       "Stand Up Paddleboarding",
	"landing.activity_rowing":    "Rowing",
	"landing.activity_rafting":   "Whitewater Rafting",
	"landing.activity_paddling":  "Paddling",
	"landing.how_title":          "How it works",
	"landing.step1_title":        "Sign in",
	"landing.step1_desc":         "Enter your email and click the magic link — no password needed.",
	"landing.step2_title":        "Connect accounts",
	"landing.step2_desc":         "Link your Garmin Connect and Kanu-EFB credentials. MFA/2FA supported. Stored encrypted.",
	"landing.step3_title":        "Set preferences",
	"landing.step3_desc":         "Choose whether to auto-create trip entries and enrich them with river data.",
	"landing.step4_title":        "Relax",
	"landing.step4_desc":         "Your activities sync automatically every day. Check the dashboard anytime.",
	"landing.cta_footer":         "No credit card. No password. Just your email.",
	"landing.beta_note":          "* Beta — works with most authenticator apps. Please report issues via feedback.",

	// ── Login ──
	"login.title":             "Sign in — EFB Connector",
	"login.heading":           "Sign in",
	"login.subtitle":          "We'll send you a magic link — no password needed.",
	"login.email_label":       "Email address",
	"login.email_placeholder": "you@example.com",
	"login.submit":            "Send login link",

	// ── Login sent ──
	"login_sent.title":     "Check your email — EFB Connector",
	"login_sent.heading":   "Check your email",
	"login_sent.message":   "We sent a login link to",
	"login_sent.expires":   "The link expires in 15 minutes.",
	"login_sent.spam":      "Didn't receive it? Check your spam folder or",
	"login_sent.try_again": "try again",

	// ── Login confirm (magic link landing page) ──
	"login_confirm.title":    "Confirm sign-in — EFB Connector",
	"login_confirm.heading":  "Confirm sign-in",
	"login_confirm.subtitle": "Click the button below to finish signing in.",
	"login_confirm.submit":   "Confirm sign-in",
	"login_confirm.hint":     "This extra step protects your login link from email security scanners, which open links automatically before you get a chance to.",

	// ── Dashboard ──
	"dashboard.title":        "Dashboard — EFB Connector",
	"dashboard.heading":      "Dashboard",
	"dashboard.signed_in_as": "Signed in as",

	// ── EFB consent banner ──
	"dashboard.efb_consent_required.heading":           "Action required on EFB",
	"dashboard.efb_consent_required.body":              "EFB requires you to accept the track-usage agreement before uploads can resume. Open Meine Tracks on EFB and click \"ich stimme zu\" once. The next sync will then run through automatically.",
	"dashboard.efb_consent_required.open_efb":          "Open Meine Tracks on EFB",
	"dashboard.efb_consent_required.confirm_consented": "I've accepted",

	// ── Credentials need re-entry banner ──
	"dashboard.creds_invalid.heading":    "Credentials need re-entry",
	"dashboard.creds_invalid.body":       "Sign-in failed during the last automatic sync. Re-enter the affected credentials so the nightly sync can resume.",
	"dashboard.creds_invalid.fix_garmin": "Check Garmin login",
	"dashboard.creds_invalid.fix_efb":    "Check EFB login",

	// ── Tracks uploaded but no logbook entries banner ──
	"dashboard.tracks_no_trips.heading": "Tracks uploaded, but no logbook entries",
	"dashboard.tracks_no_trips.body":    "Your last sync uploaded the Garmin tracks to EFB successfully, but no logbook entries (Fahrten) were created. The \"automatic trip creation\" option is disabled in your settings.",
	"dashboard.tracks_no_trips.fix":     "Enable automatic trip creation",

	// ── "No matching activities" hint banner ──
	// Shown when the last sync ran cleanly but Garmin returned zero
	// water-sport activities. The most common cause is the user recording
	// kayaking under "Other" / "Cardio" on watches without a native kayak
	// profile (e.g. Garmin Venu 3). types_seen_label is followed by a
	// <code> listing of the typeKeys we actually saw.
	"dashboard.no_activities_hint.heading":          "No matching activities found",
	"dashboard.no_activities_hint.body":             "Your last sync finished cleanly, but Garmin Connect didn't return any kayaking, canoeing, SUP or rowing activities in your selected window. We only import activities tagged as one of these water sports in Garmin.",
	"dashboard.no_activities_hint.types_seen_label": "Activity types we did see this run:",
	"dashboard.no_activities_hint.howto":            "If you recorded a kayak trip but it's tagged as \"Other\" or \"Cardio\" in Garmin Connect, open the activity, tap the pencil icon, and change the activity type to Kajakfahren. The next sync will pick it up automatically.",

	// ── "Filtered out by your selection" hint banner ──
	// Counterpart to the banner above: Garmin did return activities, but the
	// activity-type selection dropped all of them. Without this banner a
	// sailor would get the "change your activity type" advice, which is
	// exactly wrong — their activity type is already correct.
	"dashboard.filtered_out_hint.heading": "Activities filtered out by your selection",
	"dashboard.filtered_out_hint.body":    "Garmin Connect did return activities, but all of them belong to sports that aren't selected in your settings. By default we sync only paddle sports — sailing, windsurfing, surfing and motorboating are switched off. Tick the sport you want if it belongs in your EFB.",
	"dashboard.filtered_out_hint.fix":     "Choose activity types",
	"dashboard.empty_window_hint.heading": "No activities in the sync window",
	"dashboard.empty_window_hint.body":    "Garmin Connect returned no activities at all for the last %d days. To import older trips, use \"Sync a custom date range\" below — pick the day after your last trip that is already in EFB as the start date.",

	// ── Getting started ──
	"setup.heading":            "Getting Started",
	"setup.intro":              "Set up your account in four steps:",
	"setup.step1":              "Connect Garmin Connect",
	"setup.step2":              "Connect Kanu-EFB",
	"setup.step3":              "Configure preferences",
	"setup.step4":              "Run your first sync",
	"setup.configure_heading":  "Configure your preferences",
	"setup.auto_create_label":  "Automatically create EFB trip entries from synced tracks",
	"setup.auto_create_desc":   "Creates logbook entries (Fahrten) in your Kanu-EFB from synced tracks with start and end times from Garmin.",
	"setup.enrich_label":       "Enrich trip entries with river section and gauge data",
	"setup.enrich_desc":        "Adds river section name, difficulty grade, and current water level from Rivermap to your trip entries. Only applies when trip creation is enabled.",
	"setup.change_later":       "You can change these anytime in",
	"setup.save_continue":      "Save & continue",
	"setup.first_sync_heading": "Run your first sync",
	"setup.first_sync_desc":    "Everything is set up. Sync your recent Garmin activities to Kanu-EFB now.",
	"setup.first_sync_button":  "Run first sync",

	// ── Sync section ──
	"sync.last_sync":       "Last sync:",
	"sync.found":           "Found:",
	"sync.synced":          "Synced:",
	"sync.trips":           "Entries created:",
	"sync.skipped":         "Skipped:",
	"sync.skipped_tooltip": "Already uploaded in a previous run — not re-transferred.",
	"sync.all_on_efb":      "All already on EFB",
	"sync.failed":          "Failed:",
	"sync.error":           "Error:",
	"sync.syncing":         "Syncing\u2026",
	"sync.no_runs":         "No sync runs yet.",
	"sync.now":             "Sync now",
	"sync.daily_info":      "Syncs the last %d days of activities. Next automatic sync: ~00:00 UTC daily.",
	"sync.custom_range":    "Sync a custom date range",
	"sync.start_date":      "Start date",
	"sync.end_date":        "End date",
	"sync.date_range_btn":  "Sync date range",
	"sync.date_range_info": "Max range: 1 year. Larger date ranges may take a long time to sync. Same rate limit applies (1 sync per hour).",
	"sync.connect_both":    "Connect both Garmin and EFB to enable sync.",

	// ── Connection status ──
	"common.connected":      "Connected",
	"common.not_connected":  "Not connected",
	"common.not_configured": "Not configured",
	"common.needs_reauth":   "Re-enter login",

	// ── Settings ──
	"settings.title":               "Settings — EFB Connector",
	"settings.heading":             "Settings",
	"settings.subtitle":            "Manage your connections and preferences.",
	"settings.connections":         "Connections",
	"settings.garmin":              "Garmin Connect",
	"settings.efb":                 "Kanu-EFB",
	"settings.sync_prefs":          "Sync preferences",
	"settings.auto_create":         "Auto-create trip entries",
	"settings.auto_create_desc":    "Create logbook entries (Fahrten) from synced tracks",
	"settings.enrich":              "Enrich trip entries",
	"settings.enrich_desc":         "Add river section, grade, and gauge data from Rivermap",
	"settings.match_by_name":       "Match \"Other\" activities by name",
	"settings.match_by_name_desc":  "Also include activities tagged \"Other\"/\"Cardio\" in Garmin if their name mentions Kajak/Kanu/SUP/Paddel/Rudern. Useful if your watch (e.g. Venu 3) doesn't have a native kayak activity profile. Add your own words below.",
	"settings.activity_types":      "Activity types to sync",
	"settings.activity_types_desc": "Garmin files everything from kayaking to sailing under \"water sports\". By default we sync only the paddle sports — sailing, windsurfing/kitesurfing, surfing/waterskiing and motorboating stay out. Tick them if you do want them in EFB, or untick e.g. rowing if you only want paddle-kilometres on your Wanderfahrerabzeichen.",
	"settings.activity_types_save": "Save",
	"activity_type.kayak":          "Kayaking",
	"activity_type.canoe":          "Canoeing",
	"activity_type.paddle":         "Paddling",
	"activity_type.sup":            "Stand-up paddling",
	"activity_type.rowing":         "Rowing",
	"activity_type.whitewater":     "Whitewater",
	"activity_type.sailing":        "Sailing",
	"activity_type.windsurf":       "Windsurfing / kitesurfing",
	"activity_type.surfing":        "Surfing / waterskiing",
	"activity_type.motorboat":      "Motorboating",
	"activity_type.other_water":    "Other water sports",
	"settings.general":             "General",
	"settings.language":            "Language",
	"settings.language_desc":       "Choose your preferred language",
	"settings.account":             "Account",
	"settings.delete_account":      "Delete account",
	"settings.delete_desc":         "Permanently remove your account and all data",
	"settings.delete_confirm":      "Are you sure? This will permanently delete your account and all data. This cannot be undone.",

	// ── Settings: user-defined keywords for the match-by-name fallback ──
	"settings.match_by_name_keywords":      "Your own keywords",
	"settings.match_by_name_keywords_desc": "Comma-separated. An \"Other\" activity whose name contains one of these is always synced, regardless of the activity types below. Only applies while the switch is on.",
	"settings.match_by_name_keywords_hint": "e.g. Drachenboot, Outrigger",
	"settings.match_by_name_keywords_save": "Save keywords",

	// ── Garmin settings ──
	"garmin.title":             "Garmin Settings — EFB Connector",
	"garmin.heading":           "Garmin Connect",
	"garmin.subtitle":          "Link your Garmin account to sync paddling activities.",
	"garmin.current":           "Current connection",
	"garmin.account":           "Account:",
	"garmin.remove":            "Remove connection",
	"garmin.remove_confirm":    "Remove your Garmin credentials?",
	"garmin.update_heading":    "Update credentials",
	"garmin.connect_heading":   "Connect Garmin",
	"garmin.form_desc":         "Enter your Garmin Connect email and password. Credentials will be validated and stored encrypted.",
	"garmin.email_label":       "Email address",
	"garmin.email_placeholder": "you@garmin.com",
	"garmin.password_label":    "Password",
	"garmin.submit":            "Test & Save",

	// ── MFA verification ──
	"settings.mfa_heading":     "Verification Code",
	"settings.mfa_description": "Enter the 6-digit code from your authenticator app.",
	"settings.mfa_placeholder": "000000",
	"settings.mfa_submit":      "Verify",
	"settings.mfa_cancel":      "Cancel",

	// ── EFB settings ──
	"efb.title":                  "EFB Settings — EFB Connector",
	"efb.heading":                "Kanu-EFB",
	"efb.subtitle":               "Link your Kanu-EFB account to enable activity upload.",
	"efb.current":                "Current connection",
	"efb.username_label_display": "Username:",
	"efb.remove":                 "Remove connection",
	"efb.remove_confirm":         "Remove your EFB credentials?",
	"efb.update_heading":         "Update credentials",
	"efb.connect_heading":        "Connect Kanu-EFB",
	"efb.form_desc":              "Enter your Kanu-EFB username and password. Credentials will be validated against the portal and stored encrypted.",
	"efb.username_label":         "Username",
	"efb.username_placeholder":   "your-efb-username",
	"efb.password_label":         "Password",
	"efb.submit":                 "Test & Save",

	// ── Sync history ──
	"history.title":                 "Sync History — EFB Connector",
	"history.heading":               "Sync History",
	"history.count":                 "Last %d sync runs.",
	"history.date":                  "Date",
	"history.trigger":               "Trigger",
	"history.status":                "Status",
	"history.found":                 "Found",
	"history.synced":                "Synced",
	"history.trips":                 "Entries created",
	"history.skipped":               "Skipped",
	"history.skipped_tooltip":       "Already uploaded in a previous run — not re-transferred.",
	"history.failed":                "Failed",
	"history.trigger_manual_custom": "manual (custom)",
	"history.no_runs":               "No sync runs yet. Go to the dashboard to trigger your first sync.",

	// ── Feedback ──
	"feedback.cta":                 "Got feedback? Let us know!",
	"feedback.heading":             "Send us feedback",
	"feedback.category_label":      "Category",
	"feedback.category_general":    "General feedback",
	"feedback.category_bug":        "Bug report",
	"feedback.category_feature":    "Feature request",
	"feedback.message_label":       "Your message",
	"feedback.message_placeholder": "What's on your mind?",
	"feedback.cancel":              "Cancel",
	"feedback.submit":              "Send feedback",

	// ── Flash messages ──
	"flash.email_required":                   "Please enter your email address.",
	"flash.login_rate_limited":               "Too many login attempts. Please try again later.",
	"flash.generic_error":                    "Something went wrong. Please try again.",
	"flash.invalid_login_link":               "Invalid or missing login link. Please request a new one.",
	"flash.login_link_expired":               "This login link has expired. Please request a new one.",
	"flash.login_link_used":                  "This login link has already been used. Please request a new one.",
	"flash.welcome":                          "Welcome! Let's get your accounts connected.",
	"flash.logged_out":                       "You have been logged out.",
	"flash.email_password_required":          "Email and password are required.",
	"flash.garmin_invalid":                   "Garmin credentials are invalid. Please check and try again.",
	"flash.garmin_unavailable":               "Garmin is temporarily blocking connections. This usually resolves within a few minutes — please try again later. If this keeps happening, check that you can sign in at connect.garmin.com with the same email and password.",
	"flash.garmin_mfa_invalid":               "Invalid verification code. Please re-enter your credentials and try again.",
	"flash.garmin_mfa_expired":               "Verification session expired. Please re-enter your credentials.",
	"flash.save_credentials_failed":          "Failed to save credentials. Please try again.",
	"flash.garmin_saved":                     "Garmin credentials saved successfully.",
	"flash.delete_credentials_failed":        "Failed to delete credentials.",
	"flash.garmin_removed":                   "Garmin credentials removed.",
	"flash.username_password_required":       "Username and password are required.",
	"flash.efb_invalid":                      "EFB credentials are invalid. Please check and try again.",
	"flash.efb_saved":                        "EFB credentials saved successfully.",
	"flash.efb_removed":                      "EFB credentials removed.",
	"flash.efb_consent_still_required":       "It looks like consent hasn't been recorded yet. Please click \"ich stimme zu\" on EFB and try again.",
	"flash.efb_consent_confirmed":            "Thanks! Consent confirmed — sync is running now.",
	"flash.efb_consent_recheck_failed":       "Couldn't reach EFB to verify consent. Please try again in a few minutes.",
	"flash.efb_consent_recheck_rate_limited": "You've checked a few times in the last hour. Please give it a moment before trying again.",
	"flash.save_preferences_failed":          "Failed to save preferences. Please try again.",
	"flash.save_setting_failed":              "Failed to save setting. Please try again.",
	"flash.name_keywords_invalid":            "Keywords not saved: up to 20 entries of 2–40 characters each, separated by commas.",
	"flash.delete_account_failed":            "Failed to delete account. Please try again.",
	"flash.account_deleted":                  "Your account and all data have been deleted.",
	"flash.sync_rate_limited":                "You can only sync once per hour. Please try again later.",
	"flash.invalid_start_date":               "Invalid start date format.",
	"flash.invalid_end_date":                 "Invalid end date format.",
	"flash.start_before_end":                 "Start date must be before end date.",
	"flash.date_range_exceeded":              "Date range cannot exceed 365 days.",
	"flash.sync_started":                     "Sync started. This may take a few minutes.",
	"flash.feedback_sent":                    "Thank you for your feedback!",
	"flash.feedback_message_required":        "Please enter a message.",
	"flash.feedback_message_too_long":        "Message is too long (max 2000 characters).",
	"flash.feedback_rate_limited":            "You've sent too much feedback today. Please try again tomorrow.",

	// ── Email: shared chrome ──
	"email.common.greeting": "Hi,",
	"email.common.regards":  "Best",

	// ── Email: magic link ──
	"email.magic_link.subject":     "Your EFB Connector Login Link",
	"email.magic_link.intro":       "Click the link below to log in to EFB Connector:",
	"email.magic_link.cta":         "Log in to EFB Connector",
	"email.magic_link.expiry_note": "This link expires in 15 minutes.",

	// ── Email: EFB consent required ──
	"email.efb_consent.subject":     "EFB Connector: Please accept the track-usage agreement",
	"email.efb_consent.body_intro":  "EFB version 2026.1 introduced a one-time consent step for the anonymised use of your uploaded tracks. While that consent is missing, the EFB portal silently rejects every upload — sync runs, but no track ever lands.",
	"email.efb_consent.body_action": "Please open your tracks page on eFB and click \"ich stimme zu\" once:",
	"email.efb_consent.cta":         "Open Meine Tracks on eFB",
	"email.efb_consent.body_outro":  "The next scheduled sync will resume automatically afterwards — there's nothing to do on our side.",

	// ── Email: Garmin upgrade notification ──
	"email.garmin_upgrade.subject":     "EFB Connector: Garmin Integration Updated",
	"email.garmin_upgrade.intro":       "We've updated the EFB Connector's Garmin integration to improve compatibility with Garmin Connect.",
	"email.garmin_upgrade.body_action": "Your connection will be re-established automatically on the next sync. If you experience any issues, you can re-enter your Garmin credentials here:",
	"email.garmin_upgrade.cta":         "Open Garmin Settings",

	// ── Email: Garmin reconnect required ──
	"email.garmin_reconnect.subject":     "EFB Connector: Please reconnect Garmin",
	"email.garmin_reconnect.body_intro":  "Garmin no longer accepts the login saved in EFB Connector. Your activities are not being synced to eFB at the moment.",
	"email.garmin_reconnect.body_action": "Please enter your Garmin login again in the settings:",
	"email.garmin_reconnect.cta":         "Reconnect Garmin",
	"email.garmin_reconnect.body_outro":  "The nightly sync resumes after that, but it only covers the last few days. You may need to start a manual sync for older trips: use \"Sync a custom date range\" on the dashboard.",

	// ── Email: feedback notification (admin-facing) ──
	// Translator note: `email.feedback.subject` (%s) and
	// `email.feedback.user_id_label` (%d) are format strings — both
	// MUST keep their verb. Dropping it produces a broken admin
	// notification ("…(MISSING)…") that ships verbatim.
	"email.feedback.subject":        "EFB Connector Feedback [%s]",
	"email.feedback.from_label":     "From:",
	"email.feedback.user_id_label":  "user #%d",
	"email.feedback.category_label": "Category:",
	"email.feedback.message_label":  "Message:",

	// Diagnostics block auto-appended to feedback emails. `diag_activity_counts`
	// is a format string: found=%d synced=%d skipped=%d failed=%d.
	"email.feedback.diagnostics_heading":   "Diagnostics",
	"email.feedback.diag_ok":               "ok",
	"email.feedback.diag_invalid":          "credentials invalid",
	"email.feedback.diag_no_credentials":   "not configured",
	"email.feedback.diag_consent_required": "consent gate active",
	"email.feedback.diag_last_sync":        "Last sync run",
	"email.feedback.diag_no_syncs":         "No sync runs yet.",
	"email.feedback.diag_activity_counts":  "found=%d synced=%d skipped=%d failed=%d",
}
