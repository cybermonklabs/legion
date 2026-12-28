package approval_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

type signInStatus struct {
	ClientCheck            *string    `json:"client_check"`
	ClientCheckedAt        *time.Time `json:"client_checked_at"`
	LastSignInAt           *time.Time `json:"last_sign_in_at"`
	LastFailedSignInAt     *time.Time `json:"last_failed_sign_in_at"`
	LastFailedSignInReason *string    `json:"last_failed_sign_in_reason"`
	LastDecisionAt         *time.Time `json:"last_decision_at"`
}

func (r *rig) signInStatus(t *testing.T) (signInStatus, string) {
	t.Helper()
	res, err := r.srv.Client().Get(r.url + "/signin/status")
	if err != nil {
		t.Fatalf("GET /signin/status: %v", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("GET /signin/status with no credential = %d %s:\n%s", res.StatusCode, res.Header.Get("Content-Type"), body)
	}
	var status signInStatus
	if err := json.Unmarshal(body, &status); err != nil {
		t.Fatalf("GET /signin/status answered %q: %v", body, err)
	}
	return status, string(body)
}

// If this test fails because it is brittle, delete it.
func TestSignInStatusReportsWhatHappenedOnThePage(t *testing.T) {
	r := newRig(t)
	enrollmentID, key := r.benSession(t, "ben-box")
	p := r.request(t, enrollmentID, key, "deploy", nil, "", "TEST_SECRET")

	status, body := r.signInStatus(t)
	if status != (signInStatus{}) {
		t.Fatalf("GET /signin/status before anything happened = %s, want every fact null", body)
	}
	for _, want := range []string{`"client_check":null`, `"last_sign_in_at":null`, `"last_failed_sign_in_reason":null`} {
		if !strings.Contains(body, want) {
			t.Errorf("the status names no %s: %s", want, body)
		}
	}

	before := time.Now().Add(-time.Second)
	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	status, body = r.signInStatus(t)
	switch {
	case status.LastSignInAt == nil || status.LastSignInAt.Before(before):
		t.Fatalf("after ada signed in the status = %s, want the sign-in's own time", body)
	case status.LastFailedSignInAt != nil || status.LastFailedSignInReason != nil || status.LastDecisionAt != nil:
		t.Fatalf("ada's sign-in wrote a failure or a decision too: %s", body)
	}
	signedIn := *status.LastSignInAt

	b.Decide(t, p.recordID, true)
	status, body = r.signInStatus(t)
	switch {
	case status.LastDecisionAt == nil || status.LastDecisionAt.Before(signedIn):
		t.Fatalf("after ada's decision the status = %s, want the decision's own time", body)
	case !status.LastSignInAt.Equal(signedIn):
		t.Fatalf("the decision moved the last sign-in's time: %s", body)
	}

	b2 := r.browser(t)
	callback := b2.Authorize(t, b2.StartSignIn(t, "/approve/"+p.recordID), person(ada))
	u, err := url.Parse(callback)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("code", "forged-code")
	u.RawQuery = q.Encode()
	if res := b2.Get(t, u.String()); res.Status != http.StatusForbidden {
		t.Fatalf("the callback with a forged code = %d, want 403:\n%s", res.Status, res.Body)
	}
	status, body = r.signInStatus(t)
	switch {
	case status.LastFailedSignInReason == nil || *status.LastFailedSignInReason != "invalid_grant":
		t.Fatalf("after the refused exchange the status = %s, want the reason invalid_grant", body)
	case status.LastFailedSignInAt == nil:
		t.Fatalf("the failed sign-in has no time: %s", body)
	case !status.LastSignInAt.Equal(signedIn) || status.LastDecisionAt == nil:
		t.Fatalf("the failure lost an earlier fact: %s", body)
	}

	for _, forbidden := range []string{ada, ben, p.recordID, p.requestID, "TEST_SECRET", "forged-code"} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("the public status carries %q: %s", forbidden, body)
		}
	}
}

func TestSignInStatusWritesAFailedSignInWithACodeFromTheClosedSet(t *testing.T) {
	r := newRig(t)
	recordID := strings.Repeat("a", 64)
	for _, c := range []struct {
		name        string
		spoil       func(claims map[string]any)
		claims      map[string]any
		foreignKey  bool
		tokenStatus int
		tokenCode   string
		want        string
	}{
		{name: "a wrong issuer", spoil: func(c map[string]any) { c["iss"] = "https://issuer.example.com" }, want: "bad_issuer"},
		{name: "a wrong audience", spoil: func(c map[string]any) { c["aud"] = "another-client" }, want: "bad_audience"},
		{name: "a wrong nonce", spoil: func(c map[string]any) { c["nonce"] = "another-nonce" }, want: "bad_nonce"},
		{name: "an account of another domain", claims: map[string]any{"sub": "sub-" + ada, "email": ada, "email_verified": true, "hd": "other.example"}, want: "not_in_domain"},
		{name: "an unverified email", claims: map[string]any{"sub": "sub-" + ada, "email": ada, "email_verified": false, "hd": domain}, want: "email_not_verified"},
		{name: "an ID token naming no email", claims: map[string]any{"sub": "sub-" + ada, "email_verified": true, "hd": domain}, want: ""},
		{name: "an expired ID token", spoil: func(c map[string]any) { c["exp"] = time.Now().Add(-time.Hour).Unix() }, want: ""},
		{name: "a 401 naming invalid_client", tokenStatus: http.StatusUnauthorized, tokenCode: "invalid_client", want: "invalid_client"},
		{name: "a 403 naming invalid_client", tokenStatus: http.StatusForbidden, tokenCode: "invalid_client", want: "invalid_client"},
		{name: "a 403 naming unauthorized_client", tokenStatus: http.StatusForbidden, tokenCode: "unauthorized_client", want: "unauthorized_client"},
		{name: "a 400 naming no error", tokenStatus: http.StatusBadRequest, want: ""},
		{name: "a 401 naming no error", tokenStatus: http.StatusUnauthorized, want: ""},
		{name: "a 404 naming no error", tokenStatus: http.StatusNotFound, want: ""},
		{name: "a 200 naming invalid_grant", tokenStatus: http.StatusOK, tokenCode: "invalid_grant", want: ""},
		{name: "a signature by a key the provider does not serve", foreignKey: true, want: "bad_signature"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := r.st.Pool.Exec(t.Context(), `delete from signin_status`); err != nil {
				t.Fatal(err)
			}
			r.failSignIn(t, recordID, nil, false, func(u *url.URL) {
				q := u.Query()
				q.Set("code", "forged-code")
				u.RawQuery = q.Encode()
			})
			first, body := r.signInStatus(t)
			if first.LastFailedSignInReason == nil || *first.LastFailedSignInReason != "invalid_grant" || first.LastFailedSignInAt == nil {
				t.Fatalf("the first refused sign-in = %s, want invalid_grant", body)
			}

			if c.spoil != nil {
				r.issuer.SpoilIDTokens(c.spoil)
				t.Cleanup(func() { r.issuer.SpoilIDTokens(nil) })
			}
			if c.tokenStatus != 0 {
				r.issuer.FailToken(c.tokenStatus, c.tokenCode)
				t.Cleanup(func() { r.issuer.FailToken(0, "") })
			}
			claims := c.claims
			if claims == nil {
				claims = person(ada)
			}
			r.failSignIn(t, recordID, claims, c.foreignKey, nil)

			status, body := r.signInStatus(t)
			want := c.want
			if want == "" {
				want = "invalid_grant"
				if status.LastFailedSignInAt == nil || !status.LastFailedSignInAt.Equal(*first.LastFailedSignInAt) {
					t.Fatalf("after %s the failure time = %s, want the first failure's, unchanged", c.name, body)
				}
			}
			if status.LastFailedSignInReason == nil || *status.LastFailedSignInReason != want {
				t.Fatalf("after %s the reason = %s, want %q", c.name, body, want)
			}
			if r.sessions(t) != 0 {
				t.Fatalf("a refused sign-in made a session")
			}
		})
	}
}

func (r *rig) failSignIn(t *testing.T, recordID string, claims map[string]any, foreignKey bool, spoilCallback func(*url.URL)) {
	t.Helper()
	if res := r.signInCallback(t, recordID, claims, foreignKey, spoilCallback); res.Status != http.StatusForbidden {
		t.Fatalf("the refused callback = %d, want 403:\n%s", res.Status, res.Body)
	}
}

func (r *rig) signInCallback(t *testing.T, recordID string, claims map[string]any, foreignKey bool, spoilCallback func(*url.URL)) ciphertest.Response {
	t.Helper()
	if claims == nil {
		claims = person(ada)
	}
	b := r.browser(t)
	authURL := b.StartSignIn(t, "/approve/"+recordID)
	if foreignKey {
		r.issuer.EnableCodeFlow(oidctest.NewKey(t, "signing-key"), clientID, ciphertest.SignInClientSecret, ciphertest.SignInCallbacks...)
	}
	callback := b.Authorize(t, authURL, claims)
	u, err := url.Parse(callback)
	if err != nil {
		t.Fatal(err)
	}
	if spoilCallback != nil {
		spoilCallback(u)
	}
	return b.Get(t, u.String())
}

func TestSignInCallbackAnswersATokenEndpointThatCannotAnswer503(t *testing.T) {
	r := newRig(t)
	recordID := strings.Repeat("a", 64)
	for _, c := range []struct {
		name   string
		fail   func(issuer *oidctest.Issuer)
		status int
		want   string
	}{
		{"503 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusServiceUnavailable, "") }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"503 invalid_client", func(i *oidctest.Issuer) { i.FailToken(http.StatusServiceUnavailable, "invalid_client") }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"503 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusServiceUnavailable, "invalid_grant") }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"500 redirect_uri_mismatch", func(i *oidctest.Issuer) { i.FailToken(http.StatusInternalServerError, "redirect_uri_mismatch") }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"429 unauthorized_client", func(i *oidctest.Issuer) { i.FailToken(http.StatusTooManyRequests, "unauthorized_client") }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"429 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusTooManyRequests, "invalid_grant") }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"500 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusInternalServerError, "invalid_grant") }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"408 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusRequestTimeout, "invalid_grant") }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"no answer", func(i *oidctest.Issuer) { i.DropToken() }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"200 cut off mid-body", func(i *oidctest.Issuer) { i.CutToken(http.StatusOK) }, http.StatusServiceUnavailable, "issuer_unreachable"},
		{"400 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusBadRequest, "invalid_grant") }, http.StatusForbidden, "invalid_grant"},
		{"403 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusForbidden, "invalid_grant") }, http.StatusForbidden, "invalid_grant"},
		{"400 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusBadRequest, "") }, http.StatusForbidden, ""},
		{"401 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusUnauthorized, "") }, http.StatusForbidden, ""},
		{"403 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusForbidden, "") }, http.StatusForbidden, ""},
		{"404 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusNotFound, "") }, http.StatusForbidden, ""},
		{"200 invalid_grant", func(i *oidctest.Issuer) { i.FailToken(http.StatusOK, "invalid_grant") }, http.StatusForbidden, ""},
		{"302 naming no OAuth error", func(i *oidctest.Issuer) { i.FailToken(http.StatusFound, "") }, http.StatusForbidden, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, err := r.st.Pool.Exec(t.Context(), `delete from signin_status`); err != nil {
				t.Fatal(err)
			}
			c.fail(r.issuer)
			t.Cleanup(func() { r.issuer.FailToken(0, "") })
			res := r.signInCallback(t, recordID, nil, false, nil)
			unavailable := strings.Contains(res.Body, "Sign-in unavailable")
			if res.Status != c.status || unavailable != (c.status == http.StatusServiceUnavailable) {
				t.Fatalf("the callback whose token endpoint answers %s = %d, want %d, the page saying Sign-in unavailable: %t:\n%s",
					c.name, res.Status, c.status, c.status == http.StatusServiceUnavailable, res.Body)
			}
			status, body := r.signInStatus(t)
			if c.want == "" {
				if status.LastFailedSignInReason != nil || status.LastFailedSignInAt != nil {
					t.Fatalf("after a callback whose token endpoint answers %s the status = %s, want no failure written", c.name, body)
				}
			} else if status.LastFailedSignInReason == nil || *status.LastFailedSignInReason != c.want {
				t.Fatalf("after a callback whose token endpoint answers %s the reason = %s, want %q", c.name, body, c.want)
			}
			if r.sessions(t) != 0 {
				t.Fatalf("a callback whose token endpoint answers %s made a session", c.name)
			}
		})
	}
}

func TestSignInCallbackBoundsItsCodeBeforeTheExchange(t *testing.T) {
	r := newRig(t)
	recordID := strings.Repeat("a", 64)
	for _, c := range []struct {
		size      int
		exchanged bool
	}{
		{2049, false},
		{2048, true},
	} {
		t.Run(strconv.Itoa(c.size), func(t *testing.T) {
			before := len(r.issuer.TokenRequests())
			res := r.signInCallback(t, recordID, nil, false, func(u *url.URL) {
				q := u.Query()
				q.Set("code", strings.Repeat("c", c.size))
				u.RawQuery = q.Encode()
			})
			sent := len(r.issuer.TokenRequests()) - before
			if c.exchanged {
				if sent != 1 || res.Status != http.StatusForbidden {
					t.Fatalf("a callback with a %d-byte code = %d after %d token requests, want 403 after one:\n%s", c.size, res.Status, sent, res.Body)
				}
				return
			}
			if sent != 0 || res.Status != http.StatusBadRequest || !strings.Contains(res.Body, "Sign-in refused") {
				t.Fatalf("a callback with a %d-byte code = %d after %d token requests, want 400 Sign-in refused after none:\n%s", c.size, res.Status, sent, res.Body)
			}
			if status, body := r.signInStatus(t); status.LastFailedSignInReason != nil || status.LastFailedSignInAt != nil {
				t.Fatalf("a callback refused for its code's size wrote the sign-in status %s, want nothing", body)
			}
			if r.sessions(t) != 0 {
				t.Fatalf("a callback with a %d-byte code made a session", c.size)
			}
		})
	}
}

func TestSignInStatusWritesIssuerUnreachableWhenTheProviderCannotBeReached(t *testing.T) {
	r := newRig(t)
	enrollmentID, key := r.benSession(t, "ben-box")
	p := r.request(t, enrollmentID, key, "deploy", nil, "", "TEST_SECRET")

	r.issuer.FailDiscovery(http.StatusInternalServerError)
	pending := map[string]string{
		"state": "a-state", "nonce": "a-nonce", "verifier": strings.Repeat("v", 43),
		"next": "/approve/" + p.recordID,
	}
	res := r.getWith(t, "/signin/callback?"+url.Values{"code": {"a-code"}, "state": {pending["state"]}}.Encode(),
		&http.Cookie{Name: "__Host-broker-signin", Value: encodePending(t, pending)})
	if res.Status != http.StatusServiceUnavailable {
		t.Fatalf("the callback with the provider down = %d, want 503:\n%s", res.Status, res.Body)
	}
	status, body := r.signInStatus(t)
	if status.LastFailedSignInReason == nil || *status.LastFailedSignInReason != "issuer_unreachable" {
		t.Fatalf("the status after a callback the provider could not answer = %s, want issuer_unreachable", body)
	}
}

func TestSignInStatusWritesNoDecisionWhenThePostDecidedNothing(t *testing.T) {
	r := newRig(t)
	enrollmentID, key := r.benSession(t, "ben-box")
	p := r.request(t, enrollmentID, key, "deploy", nil, "", "TEST_SECRET")

	b := r.browser(t)
	b.SignIn(t, p.recordID, person(ada))
	form := ciphertest.DecisionForm(t, b.Page(t, p.recordID).Body, p.recordID)
	if form == nil {
		t.Fatalf("the page for %s offers no decision", p.recordID)
	}
	if res := b.FromPage(t, "/approve", ciphertest.Decision(form, "approve")); res.Status != http.StatusSeeOther {
		t.Fatalf("ada's approval = %d, want 303:\n%s", res.Status, res.Body)
	}
	status, body := r.signInStatus(t)
	if status.LastDecisionAt == nil {
		t.Fatalf("after ada's approval the status = %s, want the decision's own time", body)
	}
	decided := *status.LastDecisionAt
	wrote := r.statusVersion(t)

	if res := b.FromPage(t, "/approve", ciphertest.Decision(form, "approve")); res.Status != http.StatusSeeOther {
		t.Fatalf("the resend of the same form = %d, want 303:\n%s", res.Status, res.Body)
	}
	if n := r.grants(t, p.recordID); n != 1 {
		t.Fatalf("the resend left %d grants on %s, want the first approval's one", n, p.recordID)
	}
	if got := r.state(t, p.recordID); got != "approved" {
		t.Fatalf("the resend left %s in %q, want approved", p.recordID, got)
	}
	status, body = r.signInStatus(t)
	switch {
	case status.LastDecisionAt == nil:
		t.Fatalf("the resend cleared the last decision's time: %s", body)
	case !status.LastDecisionAt.Equal(decided):
		t.Fatalf("a POST that decided nothing moved the last decision's time from %s to %s: %s",
			decided.Format(time.RFC3339Nano), status.LastDecisionAt.Format(time.RFC3339Nano), body)
	}
	if again := r.statusVersion(t); again != wrote {
		t.Fatalf("a POST that decided nothing wrote signin_status again: its row version moved from %s to %s", wrote, again)
	}
}

func (r *rig) statusVersion(t *testing.T) string {
	t.Helper()
	var version string
	if err := r.st.Pool.QueryRow(context.Background(), `select xmin::text from signin_status where only_row`).Scan(&version); err != nil {
		t.Fatalf("read the signin_status row's version: %v", err)
	}
	return version
}
