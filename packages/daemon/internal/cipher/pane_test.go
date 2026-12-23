package cipher

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// paneMachineToken is the subject token the box's machine identity yields, and paneTokenType the
// subject_token_type it yields it under, as envoy's cipherclient reads a projected token.
const (
	paneMachineToken = "eyJhbGciOiJSUzI1NiJ9.e30.box-machine-signature"
	paneTokenType    = "urn:legion:params:oauth:token-type:kubernetes-service-account"
	paneSession      = "01940a6e-7c1f-7d43-9b55-0d4c0e2b6f31"
)

// staticIdentity is a machine identity that yields one token, or err.
type staticIdentity struct {
	token, tokenType string
	err              error
	reads            int
	mu               sync.Mutex
}

func (s *staticIdentity) Token(context.Context) (string, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	return s.token, s.tokenType, s.err
}

// paneCall is one call the stub broker received: its method, path, credential headers and body.
type paneCall struct {
	method, path, authorization, tokenType, proof, contentType string
	body                                                       map[string]any
}

// paneBrokerStub serves the two pane-session routes as the contract writes them: a registration
// is answered the row as stored, bound to the machine paneMachineSubject, the session, the
// thumbprint and the generation the write sent, lasting until paneExpiry; a release is answered
// {"session": <sent>, "released": 1}. A test replaces either answer with answer, status first.
type paneBrokerStub struct {
	t *testing.T

	mu       sync.Mutex
	calls    []paneCall
	register func(body map[string]any) (int, http.Header, string)
	release  func(body map[string]any) (int, http.Header, string)
}

const paneMachineSubject = "system:serviceaccount:legion:legion-daemon"

var paneExpiry = time.Date(2026, 12, 23, 13, 0, 0, 0, time.UTC)

func newPaneBrokerStub(t *testing.T) (*paneBrokerStub, *Client, *staticIdentity) {
	t.Helper()
	b := &paneBrokerStub{t: t}
	b.register = func(body map[string]any) (int, http.Header, string) {
		return http.StatusOK, nil, mustJSON(t, map[string]any{
			"machine": paneMachineSubject, "session": body["session"], "thumbprint": body["thumbprint"],
			"generation": body["generation"], "expires_at": paneExpiry,
		})
	}
	b.release = func(body map[string]any) (int, http.Header, string) {
		return http.StatusOK, nil, mustJSON(t, map[string]any{"session": body["session"], "released": 1})
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/oauth/exchange/pane-sessions", func(w http.ResponseWriter, r *http.Request) { b.serve(w, r, b.register) })
	mux.HandleFunc("POST /v1/oauth/exchange/pane-sessions/release", func(w http.ResponseWriter, r *http.Request) { b.serve(w, r, b.release) })
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	identity := &staticIdentity{token: paneMachineToken, tokenType: paneTokenType}
	return b, &Client{URL: server.URL, HTTP: server.Client(), Machine: identity, Log: slog.New(slog.DiscardHandler)}, identity
}

func (b *paneBrokerStub) serve(w http.ResponseWriter, r *http.Request, answer func(map[string]any) (int, http.Header, string)) {
	raw, _ := io.ReadAll(r.Body)
	call := paneCall{
		method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization"),
		tokenType: r.Header.Get("X-Subject-Token-Type"), proof: r.Header.Get("Proof"), contentType: r.Header.Get("Content-Type"),
	}
	if err := json.Unmarshal(raw, &call.body); err != nil {
		b.t.Errorf("the body %q of %s is not JSON: %v", raw, r.URL.Path, err)
	}
	b.mu.Lock()
	b.calls = append(b.calls, call)
	b.mu.Unlock()
	status, header, body := answer(call.body)
	for name, values := range header {
		w.Header()[name] = values
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (b *paneBrokerStub) received() []paneCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.calls)
}

// answering is an answer of status and body whatever was sent.
func answering(status int, body string) func(map[string]any) (int, http.Header, string) {
	return func(map[string]any) (int, http.Header, string) { return status, nil, body }
}

// keysOf is the sorted keys of body.
func keysOf(body map[string]any) []string {
	keys := make([]string, 0, len(body))
	for key := range body {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// A pane registration is POST /v1/oauth/exchange/pane-sessions with exactly the contract's body —
// the session, the thumbprint of the pane's own key and the launch generation, 0 included — sent
// under the box's machine identity: its subject token as the Authorization bearer and its
// subject_token_type beside it, and no launcher proof. The broker's row as stored is its answer,
// and the registration answers when that row lapses.
func TestAPaneRegistrationSendsTheContractsBodyUnderTheMachineIdentity(t *testing.T) {
	t.Parallel()
	for _, generation := range []int64{7, 0} {
		b, c, _ := newPaneBrokerStub(t)
		row, err := c.RegisterPaneSession(context.Background(), paneSession, testThumbprint, generation)
		if err != nil {
			t.Fatalf("RegisterPaneSession at generation %d: %v", generation, err)
		}
		if !row.ExpiresAt.Equal(paneExpiry) || row.Machine != paneMachineSubject {
			t.Errorf("RegisterPaneSession at generation %d answered %+v, want the row's machine %s and expires_at %v", generation, row, paneMachineSubject, paneExpiry)
		}
		calls := b.received()
		if len(calls) != 1 {
			t.Fatalf("the broker received %d calls at generation %d, want one registration", len(calls), generation)
		}
		call := calls[0]
		if call.method != http.MethodPost || call.path != "/v1/oauth/exchange/pane-sessions" {
			t.Errorf("the registration went to %s %s, want POST /v1/oauth/exchange/pane-sessions", call.method, call.path)
		}
		if call.authorization != "Bearer "+paneMachineToken || call.tokenType != paneTokenType {
			t.Errorf("the registration presented Authorization %q and X-Subject-Token-Type %q, want the machine identity's token and type", call.authorization, call.tokenType)
		}
		if call.proof != "" || call.contentType != "application/json" {
			t.Errorf("the registration carried Proof %q and Content-Type %q, want no launcher proof and JSON", call.proof, call.contentType)
		}
		if got := keysOf(call.body); !slices.Equal(got, []string{"generation", "session", "thumbprint"}) {
			t.Errorf("the registration's body has the keys %q, want exactly generation, session and thumbprint", got)
		}
		if call.body["session"] != paneSession || call.body["thumbprint"] != testThumbprint || call.body["generation"] != float64(generation) {
			t.Errorf("the registration's body = %v, want session %s, thumbprint %s and generation %d", call.body, paneSession, testThumbprint, generation)
		}
	}
}

// An answer that is not the registration as written is no registration: another session or
// another key is an *AnswerMismatchError, a later generation a *SupersededError (a later launch's
// row the broker kept), each permanent; an answer naming no machine, no expiry, or no JSON at all
// is an error too, never a registration the pane could trade under.
func TestAPaneRegistrationRefusesAnAnswerOtherThanTheWrite(t *testing.T) {
	t.Parallel()
	row := func(change func(map[string]any)) string {
		answer := map[string]any{"machine": paneMachineSubject, "session": paneSession, "thumbprint": testThumbprint, "generation": 4, "expires_at": paneExpiry}
		change(answer)
		return mustJSON(t, answer)
	}
	for _, tc := range []struct {
		name   string
		body   string
		check  func(error) bool
		phrase string
	}{
		{"another session", row(func(a map[string]any) { a["session"] = "another-session" }), func(err error) bool {
			var mismatch *AnswerMismatchError
			return errors.As(err, &mismatch) && mismatch.Field == "session" && IsPermanent(err)
		}, "another-session"},
		{"another key", row(func(a map[string]any) { a["thumbprint"] = "B" + testThumbprint[1:] }), func(err error) bool {
			var mismatch *AnswerMismatchError
			return errors.As(err, &mismatch) && mismatch.Field == "thumbprint" && IsPermanent(err)
		}, "thumbprint"},
		{"a later generation", row(func(a map[string]any) { a["generation"] = 5 }), func(err error) bool {
			var superseded *SupersededError
			return errors.As(err, &superseded) && superseded.Sent == 4 && superseded.Answered == 5 && IsPermanent(err)
		}, "generation 5"},
		{"no machine", row(func(a map[string]any) { delete(a, "machine") }), func(err error) bool { return err != nil }, "machine"},
		{"no expiry", row(func(a map[string]any) { delete(a, "expires_at") }), func(err error) bool { return err != nil }, "expires_at"},
		{"no JSON", "<html>bad gateway</html>", func(err error) bool { return err != nil }, "not the contract's shape"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, c, _ := newPaneBrokerStub(t)
			b.register = answering(http.StatusOK, tc.body)
			row, err := c.RegisterPaneSession(context.Background(), paneSession, testThumbprint, 4)
			if !tc.check(err) || row != (PaneSessionRow{}) {
				t.Fatalf("RegisterPaneSession answered %+v, %v; want the refusal of %s", row, err, tc.name)
			}
			if !strings.Contains(err.Error(), tc.phrase) {
				t.Errorf("RegisterPaneSession = %q, want it to name %q", err, tc.phrase)
			}
			if strings.Contains(err.Error(), paneMachineToken) {
				t.Errorf("RegisterPaneSession = %q, which quotes the machine token", err)
			}
		})
	}
}

// A registration names a key and is made under the box's identity, or it is not sent: no
// thumbprint is a *MissingThumbprintError, permanent, and a client with no machine identity, or an
// identity that cannot be read, sends nothing either, with an error that quotes no token.
func TestAPaneRegistrationSendsNothingWithoutAKeyOrAnIdentity(t *testing.T) {
	t.Parallel()
	b, c, _ := newPaneBrokerStub(t)
	var missing *MissingThumbprintError
	if _, err := c.RegisterPaneSession(context.Background(), paneSession, "", 1); !errors.As(err, &missing) || !IsPermanent(err) {
		t.Errorf("RegisterPaneSession with no thumbprint = %v, want a permanent *MissingThumbprintError", err)
	}
	none := &Client{URL: c.URL, HTTP: c.HTTP, Log: c.Log}
	if _, err := none.RegisterPaneSession(context.Background(), paneSession, testThumbprint, 1); err == nil {
		t.Error("RegisterPaneSession with no machine identity succeeded, want an error")
	}
	unread := &Client{URL: c.URL, HTTP: c.HTTP, Log: c.Log, Machine: &staticIdentity{err: errors.New("read the projected token file: no such file or directory")}}
	if _, err := unread.RegisterPaneSession(context.Background(), paneSession, testThumbprint, 1); err == nil || !strings.Contains(err.Error(), "no such file") {
		t.Errorf("RegisterPaneSession with an identity that cannot be read = %v, want an error naming why", err)
	}
	if calls := b.received(); len(calls) != 0 {
		t.Errorf("the broker received %d calls, want none for a registration with no key or no identity", len(calls))
	}
}

// The broker's refusals reach the caller as *APIError with its code: a registrar it does not list
// yet (403 PANE_REGISTRAR_NOT_LISTED) is no permanent refusal, since applying the deployment's
// BROKER_PANE_REGISTRARS changes it with nothing of the daemon changed; a name another registrar
// holds (409) and a body it refuses (400) are permanent. A 503 with a Retry-After is no permanent
// refusal and closes the route: a registration made before the wait has passed, with no room in
// its context for the wait, sends nothing.
func TestAPaneRegistrationReadsTheBrokersRefusals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status    int
		code      string
		permanent bool
	}{
		{http.StatusForbidden, "PANE_REGISTRAR_NOT_LISTED", false},
		{http.StatusUnauthorized, "MACHINE_TOKEN_EXPIRED", false},
		{http.StatusConflict, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", true},
		{http.StatusBadRequest, "THUMBPRINT_INVALID", true},
		{http.StatusInternalServerError, "INTERNAL", false},
	} {
		b, c, _ := newPaneBrokerStub(t)
		b.register = answering(tc.status, mustJSON(t, map[string]string{"code": tc.code, "error": "refused"}))
		_, err := c.RegisterPaneSession(context.Background(), paneSession, testThumbprint, 1)
		var refused *APIError
		if !errors.As(err, &refused) || refused.Status != tc.status || refused.Code != tc.code || IsPermanent(err) != tc.permanent {
			t.Errorf("RegisterPaneSession against %d %s = %v (permanent %v), want that *APIError, permanent %v", tc.status, tc.code, err, IsPermanent(err), tc.permanent)
		}
	}
	b, c, _ := newPaneBrokerStub(t)
	b.register = func(map[string]any) (int, http.Header, string) {
		return http.StatusServiceUnavailable, http.Header{"Retry-After": {"30"}}, mustJSON(t, map[string]string{"code": "KEY_SET_UNAVAILABLE", "error": "the key set could not be read"})
	}
	if _, err := c.RegisterPaneSession(context.Background(), paneSession, testThumbprint, 1); err == nil || IsPermanent(err) {
		t.Fatalf("RegisterPaneSession against a 503 = %v, want a refusal that is not permanent", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, err := c.RegisterPaneSession(ctx, paneSession, testThumbprint, 1); err == nil || IsPermanent(err) {
		t.Fatalf("RegisterPaneSession inside the 503's wait = %v, want a refusal that is not permanent", err)
	}
	if calls := b.received(); len(calls) != 1 {
		t.Errorf("the broker received %d registrations, want the one the 503 answered and none inside its wait", len(calls))
	}
}

// A pane's release is POST /v1/oauth/exchange/pane-sessions/release with exactly the contract's
// body, the session and the generation, under the same machine identity. Only a 200 that names
// the session sent says it is released, whether or not a live row was (released 0 or 1); any
// other answer releases nothing and is an error, and a 404 or 405 is a broker with no such route.
func TestAPaneReleaseSendsTheContractsBodyAndReadsTheAnswer(t *testing.T) {
	t.Parallel()
	b, c, _ := newPaneBrokerStub(t)
	if err := c.ReleasePaneSession(context.Background(), paneSession, 6); err != nil {
		t.Fatalf("ReleasePaneSession: %v", err)
	}
	calls := b.received()
	if len(calls) != 1 {
		t.Fatalf("the broker received %d calls, want one release", len(calls))
	}
	call := calls[0]
	if call.path != "/v1/oauth/exchange/pane-sessions/release" || call.authorization != "Bearer "+paneMachineToken || call.tokenType != paneTokenType || call.proof != "" {
		t.Errorf("the release went to %s with Authorization %q, X-Subject-Token-Type %q and Proof %q; want the release route under the machine identity and no proof",
			call.path, call.authorization, call.tokenType, call.proof)
	}
	if got := keysOf(call.body); !slices.Equal(got, []string{"generation", "session"}) || call.body["session"] != paneSession || call.body["generation"] != float64(6) {
		t.Errorf("the release's body = %v, want exactly session %s and generation 6", call.body, paneSession)
	}
	for _, tc := range []struct {
		name   string
		status int
		body   string
		ok     bool
		check  func(error) bool
	}{
		{"nothing live to release", http.StatusOK, mustJSON(t, map[string]any{"session": paneSession, "released": 0}), true, nil},
		{"another session", http.StatusOK, mustJSON(t, map[string]any{"session": "another-session", "released": 1}), false, nil},
		{"no count", http.StatusOK, mustJSON(t, map[string]any{"session": paneSession}), false, nil},
		{"no body", http.StatusOK, "", false, nil},
		{"no route", http.StatusNotFound, "404 page not found", false, func(err error) bool {
			var refused *APIError
			return errors.As(err, &refused) && refused.RouteUnserved()
		}},
		{"an outage", http.StatusBadGateway, "bad gateway", false, func(err error) bool { return err != nil && !IsPermanent(err) }},
	} {
		b, c, _ := newPaneBrokerStub(t)
		b.release = answering(tc.status, tc.body)
		err := c.ReleasePaneSession(context.Background(), paneSession, 6)
		if (err == nil) != tc.ok || (tc.check != nil && !tc.check(err)) {
			t.Errorf("ReleasePaneSession answered %s = %v, want released %v", tc.name, err, tc.ok)
		}
	}
	none := &Client{URL: c.URL, HTTP: c.HTTP, Log: c.Log}
	if err := none.ReleasePaneSession(context.Background(), paneSession, 6); err == nil {
		t.Error("ReleasePaneSession with no machine identity succeeded, want an error")
	}
}

// A pane's key is the key `agent-secrets keygen` writes as key.pem — a PKCS#8 P-256 private key
// in one PEM block — and its thumbprint is RFC 7638's over that key's public JWK, here computed
// from the members the RFC names rather than by the code under test. Each call is a fresh key.
func TestANewPaneKeyIsAP256KeyInPKCS8AndItsThumbprint(t *testing.T) {
	t.Parallel()
	first, thumb, err := NewPaneKey()
	if err != nil {
		t.Fatalf("NewPaneKey: %v", err)
	}
	key := parsePaneKey(t, first)
	if want := rfc7638(&key.PublicKey); thumb != want {
		t.Errorf("NewPaneKey's thumbprint = %q, want %q, RFC 7638's over the key's public JWK", thumb, want)
	}
	second, again, err := NewPaneKey()
	if err != nil {
		t.Fatalf("NewPaneKey a second time: %v", err)
	}
	if parsePaneKey(t, second).Equal(key) || again == thumb {
		t.Error("two calls of NewPaneKey answered the same key, want a fresh key each time")
	}
}

func parsePaneKey(t *testing.T, raw []byte) *ecdsa.PrivateKey {
	t.Helper()
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" || len(strings.TrimSpace(string(rest))) != 0 {
		t.Fatalf("the pane key %q is not one PRIVATE KEY PEM block", raw)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		t.Fatalf("the pane key is no PKCS#8 key: %v", err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		t.Fatalf("the pane key is %T, want a P-256 ECDSA key", parsed)
	}
	return key
}

// rfc7638 is the RFC 7638 thumbprint of an EC P-256 public key: SHA-256 over the JSON of its
// required members crv, kty, x and y, in that order with no white space, base64url with no
// padding.
func rfc7638(pub *ecdsa.PublicKey) string {
	b64 := base64.RawURLEncoding.EncodeToString
	x, y := pub.X.FillBytes(make([]byte, 32)), pub.Y.FillBytes(make([]byte, 32))
	sum := sha256.Sum256([]byte(`{"crv":"P-256","kty":"EC","x":"` + b64(x) + `","y":"` + b64(y) + `"}`))
	return b64(sum[:])
}
