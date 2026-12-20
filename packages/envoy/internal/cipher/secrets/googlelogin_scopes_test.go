package secrets_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const (
	tokenInfoOwner  = "ada@example.com"
	tokenInfoMinted = "ya29.minted-token"
	tokenInfoLogin  = `{"type":"authorized_user","client_id":"client-id","cli` + `ent_secret":"client-secret","ref` + `resh_token":"refresh-token"}`
)

// readLoginScopes and fullLoginScopes are the two logins' declared scopes as MintRequest carries
// them, whole scope URLs (policy.Secret.ScopeURLs).
var (
	readLoginScopes = scopeURLs("cloud-platform.read-only", "userinfo.email")
	fullLoginScopes = scopeURLs("cloud-platform", "userinfo.email")
)

func scopeURLs(names ...string) []string {
	urls := make([]string, len(names))
	for i, name := range names {
		urls[i] = "https://www.googleapis.com/auth/" + name
	}
	return urls
}

// tokenInfoFixture is a captured tokeninfo answer (testdata/google-tokeninfo), with change applied
// to its fields.
func tokenInfoFixture(t *testing.T, file string, change func(map[string]any)) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "google-tokeninfo", file))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(fields)
	}
	answer, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return answer
}

// tokenInfoStand is Google's token endpoint at /token, which mints tokenInfoMinted, and its
// tokeninfo endpoint at /tokeninfo, which answers status and body for that token and counts each
// call; a tokeninfo call that carries any other token, or the token anywhere but its form body,
// fails the test.
func tokenInfoStand(t *testing.T, status int, body []byte, calls *atomic.Int64) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"acc` + `ess_token":"` + tokenInfoMinted + `","expires_in":3599}`))
	})
	mux.HandleFunc("/tokeninfo", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPost || r.URL.RawQuery != "" {
			t.Errorf("tokeninfo was asked %s %s; want a POST with no query, so the token stays out of every URL", r.Method, r.URL)
		}
		if err := r.ParseForm(); err != nil || r.PostForm.Get("access_token") != tokenInfoMinted {
			t.Errorf("tokeninfo's form = %v (%v); want the minted token as access_token", r.PostForm, err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write(body)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func mintChecked(t *testing.T, server *httptest.Server, scopes []string, owner string) (secrets.Minted, error) {
	t.Helper()
	login := secrets.GoogleLogin{TokenURL: server.URL + "/token", TokenInfoURL: server.URL + "/tokeninfo", HTTP: server.Client()}
	return login.Mint(t.Context(), secrets.MintRequest{
		Name: "gcloud-read.ada", Source: "gcloud-read.ada", Type: "google-login", Value: tokenInfoLogin, Owner: owner, GoogleScopes: scopes,
	})
}

// TestGoogleLoginMintChecksEachTokenAgainstTheDeclaredScopesAndTheOwner: a google-login secret that
// declares its scopes is a person's login, and a refresh token can carry more than the consent the
// person gave for it (Google merges earlier grants into one consent), so every token minted from
// it is read back at tokeninfo before it is released. A token whose scopes are not exactly the
// declared ones, or whose account is not the secret's owner, is refused and released to nobody;
// the planted extra cloud-platform on a read login is the case the read login exists to refuse.
// Google's alias email counts as userinfo.email, and openid, which reaches no API, may ride along
// with a declared userinfo scope and with nothing else.
func TestGoogleLoginMintChecksEachTokenAgainstTheDeclaredScopesAndTheOwner(t *testing.T) {
	for _, tc := range []struct {
		name     string
		declared []string
		file     string
		change   func(map[string]any)
		mentions []string
	}{
		{name: "the read login as declared", declared: readLoginScopes, file: "read-login.json"},
		{name: "the full login as declared", declared: fullLoginScopes, file: "full-login.json"},
		{name: "an account in another case", declared: readLoginScopes, file: "read-login.json",
			change: func(f map[string]any) { f["email"] = "Ada@Example.com" }},
		{name: "cloud-platform planted on the read login", declared: readLoginScopes, file: "read-login.json",
			change: func(f map[string]any) {
				f["scope"] = f["scope"].(string) + " https://www.googleapis.com/auth/cloud-platform"
			},
			mentions: []string{"cloud-platform", "beyond"}},
		{name: "the full login stored as the read login", declared: readLoginScopes, file: "full-login.json",
			mentions: []string{"cloud-platform", "cloud-platform.read-only"}},
		{name: "openid beside the declared scopes", declared: readLoginScopes, file: "read-login.json",
			change: func(f map[string]any) { f["scope"] = f["scope"].(string) + " openid" }},
		{name: "openid and cloud-platform beside the read login's scopes", declared: readLoginScopes, file: "read-login.json",
			change: func(f map[string]any) {
				f["scope"] = f["scope"].(string) + " openid https://www.googleapis.com/auth/cloud-platform"
			},
			mentions: []string{"carries cloud-platform beyond"}},
		{name: "openid beside a set that declares no userinfo scope", declared: scopeURLs("cloud-platform.read-only"), file: "read-login.json",
			change: func(f map[string]any) {
				f["scope"] = "openid https://www.googleapis.com/auth/cloud-platform.read-only"
			},
			mentions: []string{"openid"}},
		{name: "a declared scope missing", declared: readLoginScopes, file: "read-login.json",
			change:   func(f map[string]any) { f["scope"] = "email https://www.googleapis.com/auth/userinfo.email" },
			mentions: []string{"cloud-platform.read-only", "lacks"}},
		{name: "no scope field at all", declared: readLoginScopes, file: "read-login.json",
			change:   func(f map[string]any) { delete(f, "scope") },
			mentions: []string{"lacks"}},
		{name: "another person's account", declared: readLoginScopes, file: "read-login.json",
			change: func(f map[string]any) { f["email"] = "bob@example.com" }, mentions: []string{"bob@example.com", tokenInfoOwner}},
		{name: "no account at all", declared: readLoginScopes, file: "read-login.json",
			change: func(f map[string]any) { delete(f, "email") }, mentions: []string{"names no account", tokenInfoOwner}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			server := tokenInfoStand(t, http.StatusOK, tokenInfoFixture(t, tc.file, tc.change), &calls)
			minted, err := mintChecked(t, server, tc.declared, tokenInfoOwner)
			if calls.Load() != 1 {
				t.Fatalf("tokeninfo was asked %d times; want once for the one token minted", calls.Load())
			}
			if tc.mentions == nil {
				if err != nil || minted.Value != tokenInfoMinted {
					t.Fatalf("Mint = %q, %v; want the minted token released", minted.Value, err)
				}
				return
			}
			if minted.Value != "" || secrets.MintErrorClass(err) != "refused" {
				t.Fatalf("Mint = %q, %v (class %s); want nothing released and class refused", minted.Value, err, secrets.MintErrorClass(err))
			}
			for _, word := range tc.mentions {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("Mint's refusal %q does not name %q", err, word)
				}
			}
			for _, credential := range []string{tokenInfoMinted, "refresh-token", "client-secret"} {
				if strings.Contains(err.Error(), credential) {
					t.Fatalf("Mint's refusal leaked %q: %q", credential, err)
				}
			}
		})
	}
}

// TestGoogleLoginMintOfALoginThatDeclaresNoScopesAsksNoTokenInfo: a google-login secret with no
// scopes tag declares nothing to check a token against, so its mint makes the one refresh call it
// always made and releases the token, whatever account the secret's owner names.
func TestGoogleLoginMintOfALoginThatDeclaresNoScopesAsksNoTokenInfo(t *testing.T) {
	var calls atomic.Int64
	server := tokenInfoStand(t, http.StatusOK, tokenInfoFixture(t, "full-login.json", nil), &calls)
	minted, err := mintChecked(t, server, nil, "someone-else@example.com")
	if err != nil || minted.Value != tokenInfoMinted || calls.Load() != 0 {
		t.Fatalf("Mint with no declared scopes = %q, %v after %d tokeninfo calls; want the token and no call", minted.Value, err, calls.Load())
	}
}

// TestGoogleLoginMintNamesATokenInfoFailureAsUpstream: tokeninfo failing to describe a token Google
// has just minted is Google's failure, not the login's, whatever status it answers, so the broker's
// operator is pointed at Google and the login's owner is not told to sign in again; the token is
// released to nobody, since nothing has shown it is the one the person consented to.
func TestGoogleLoginMintNamesATokenInfoFailureAsUpstream(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   []byte
	}{
		{"a 400", http.StatusBadRequest, []byte(`{"error":"invalid_token","error_description":"Invalid Value"}`)},
		{"a 503", http.StatusServiceUnavailable, []byte(`unavailable`)},
		{"an answer that is no JSON object", http.StatusOK, []byte(`[1,2]`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int64
			server := tokenInfoStand(t, tc.status, tc.body, &calls)
			minted, err := mintChecked(t, server, readLoginScopes, tokenInfoOwner)
			if minted.Value != "" || secrets.MintErrorClass(err) != "upstream" || strings.Contains(err.Error(), "sign-in") {
				t.Fatalf("Mint against tokeninfo's %s = %q, %v (class %s); want nothing released, class upstream, no sign-in advice", tc.name, minted.Value, err, secrets.MintErrorClass(err))
			}
			if strings.Contains(err.Error(), tokenInfoMinted) || strings.Contains(err.Error(), "Invalid Value") {
				t.Fatalf("Mint's error quotes the token or Google's text: %q", err)
			}
		})
	}
}
