package garmin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"efb-connector/internal/crypto"
)

// tokenAwareScript stands in for garmin_fetch.py validate-mfa on top of
// garminconnect 0.3.17 with return_on_mfa=True: a cached token always wins
// over the password, and a rejected one is an error, not a re-login.
const tokenAwareScript = `import json, os, sys
creds = json.loads(sys.stdin.readline())
path = os.path.join(creds["tokenstore"], "garmin_tokens.json")

def reply(status, message=""):
    print(json.dumps({"status": status, "message": message}), flush=True)
    if status != "needs_mfa":
        sys.exit(0 if status == "ok" else 1)

if os.path.exists(path):
    with open(path) as f:
        if json.load(f)["di_token"] == "dead":
            reply("error", "Failed to retrieve social profile")
    reply("ok")
if creds["password"] != "right":
    reply("error", "401 Unauthorized (Invalid Username or Password)")
if creds["email"].startswith("mfa"):
    reply("needs_mfa")
    if json.loads(sys.stdin.readline())["mfa_code"] != "123456":
        reply("error", "Invalid verification code")
with open(path, "w") as f:
    json.dump({"di_token": "new"}, f)
reply("ok")
`

const (
	liveToken = `{"di_token": "live"}`
	deadToken = `{"di_token": "dead"}`
	newToken  = `{"di_token": "new"}`
)

// forEachKeyMode runs fn with and without token encryption.
func forEachKeyMode(t *testing.T, fn func(t *testing.T, key []byte)) {
	t.Helper()
	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	t.Run("encrypted", func(t *testing.T) { fn(t, key) })
	t.Run("plaintext", func(t *testing.T) { fn(t, nil) })
}

// seedToken stores token in a new token store the way the provider would.
func seedToken(t *testing.T, key []byte, token string) string {
	t.Helper()
	dir := t.TempDir()
	name, data := "garmin_tokens.json", []byte(token)
	if key != nil {
		enc, err := crypto.Encrypt(data, key)
		if err != nil {
			t.Fatalf("Encrypt: %v", err)
		}
		name, data = name+".enc", enc
	}
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		t.Fatalf("seed token: %v", err)
	}
	return dir
}

func storedToken(t *testing.T, key []byte, dir string) string {
	t.Helper()
	if key != nil {
		plain := t.TempDir()
		decryptTokenStore(key, dir, plain)
		dir = plain
	}
	data, err := os.ReadFile(filepath.Join(dir, "garmin_tokens.json"))
	if err != nil {
		t.Fatalf("read stored token: %v", err)
	}
	return string(data)
}

func TestValidateWithMFA_TestsSubmittedPassword(t *testing.T) {
	tests := []struct {
		name, cached, password string
		wantErr                error
		wantToken              string
	}{
		{"dead token, right password", deadToken, "right", nil, newToken},
		{"live token, right password", liveToken, "right", nil, newToken},
		{"live token, wrong password", liveToken, "wrong", ErrGarminAuth, liveToken},
		{"dead token, wrong password", deadToken, "wrong", ErrGarminAuth, deadToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			forEachKeyMode(t, func(t *testing.T, key []byte) {
				p := NewPythonGarminProvider(writeMFAScript(t, tokenAwareScript), key)
				defer p.Close()
				store := seedToken(t, key, tt.cached)

				_, err := p.ValidateWithMFA(context.Background(), 7, GarminCredentials{
					Email: "e@example.com", Password: tt.password, TokenStorePath: store,
				})
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("err = %v, want %v", err, tt.wantErr)
				}
				if got := storedToken(t, key, store); got != tt.wantToken {
					t.Errorf("stored token = %s, want %s", got, tt.wantToken)
				}
			})
		})
	}
}

func TestCompleteMFA_ReplacesTokensOnlyOnSuccess(t *testing.T) {
	tests := []struct {
		name, code string // empty code: the user never submits one
		wantToken  string
	}{
		{"right code", "123456", newToken},
		{"wrong code", "000000", liveToken},
		{"abandoned", "", liveToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			forEachKeyMode(t, func(t *testing.T, key []byte) {
				p := NewPythonGarminProvider(writeMFAScript(t, tokenAwareScript), key)
				defer p.Close()
				store := seedToken(t, key, liveToken)

				status, err := p.ValidateWithMFA(context.Background(), 7, GarminCredentials{
					Email: "mfa@example.com", Password: "right", TokenStorePath: store,
				})
				if err != nil || status != "needs_mfa" {
					t.Fatalf("ValidateWithMFA = %q, %v; want needs_mfa", status, err)
				}
				if got := storedToken(t, key, store); got != liveToken {
					t.Errorf("token while the code is pending = %s, want %s", got, liveToken)
				}
				if tt.code == "" {
					p.Close()
				} else if _, err := p.CompleteMFA(7, tt.code); (err == nil) != (tt.code == "123456") {
					t.Errorf("CompleteMFA(%s) = %v", tt.code, err)
				}
				if got := storedToken(t, key, store); got != tt.wantToken {
					t.Errorf("stored token = %s, want %s", got, tt.wantToken)
				}
			})
		})
	}
}

func TestValidateWithMFA_CreatesMissingTokenStore(t *testing.T) {
	forEachKeyMode(t, func(t *testing.T, key []byte) {
		p := NewPythonGarminProvider(writeMFAScript(t, tokenAwareScript), key)
		defer p.Close()
		store := filepath.Join(t.TempDir(), "7")

		_, err := p.ValidateWithMFA(context.Background(), 7, GarminCredentials{
			Email: "e@example.com", Password: "right", TokenStorePath: store,
		})
		if err != nil {
			t.Fatalf("ValidateWithMFA: %v", err)
		}
		if got := storedToken(t, key, store); got != newToken {
			t.Errorf("stored token = %s, want %s", got, newToken)
		}
	})
}

func TestValidateWithMFA_UnwritableTokenStoreFails(t *testing.T) {
	forEachKeyMode(t, func(t *testing.T, key []byte) {
		p := NewPythonGarminProvider(writeMFAScript(t, tokenAwareScript), key)
		defer p.Close()
		file := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatalf("write file: %v", err)
		}

		status, err := p.ValidateWithMFA(context.Background(), 7, GarminCredentials{
			Email: "e@example.com", Password: "right", TokenStorePath: filepath.Join(file, "7"),
		})
		if !errors.Is(err, ErrGarminUnavailable) || status != "" {
			t.Errorf("ValidateWithMFA = %q, %v; want \"\", ErrGarminUnavailable", status, err)
		}
	})
}

func TestCompleteMFA_ReturnsLatestSubmission(t *testing.T) {
	p := NewPythonGarminProvider(writeMFAScript(t, tokenAwareScript), nil)
	defer p.Close()

	var latest GarminCredentials
	for _, email := range []string{"mfa-a@example.com", "mfa-b@example.com"} {
		latest = GarminCredentials{Email: email, Password: "right", TokenStorePath: t.TempDir()}
		status, err := p.ValidateWithMFA(context.Background(), 7, latest)
		if err != nil || status != "needs_mfa" {
			t.Fatalf("ValidateWithMFA = %q, %v; want needs_mfa", status, err)
		}
	}
	creds, err := p.CompleteMFA(7, "123456")
	if err != nil {
		t.Fatalf("CompleteMFA: %v", err)
	}
	if creds != latest {
		t.Errorf("CompleteMFA returned %+v, want the latest submission %+v", creds, latest)
	}
}
