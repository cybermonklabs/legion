//go:build linux

package helper

import (
	"context"
	"crypto"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const failAlways = 1 << 30

type fakeBroker struct {
	mu                 sync.Mutex
	srv                *httptest.Server
	enrolled           map[string]string
	byTP               map[string]string
	runtimeIDToID      map[string]string
	leaseExpiry        map[string]time.Time
	posts              []map[string]any
	deletes            []string
	renews             int
	conflicts          int
	failFirst          int
	revokeFirstGate    chan struct{}
	revokeFailFirst    int
	revokeAttempts     int
	lease              time.Duration
	seen               map[string]bool
	revokeForbidden    map[string]bool
	revokeNotEnrolling map[string]bool
	next               int

	lastAuthorization      string
	enrollUnauthorizedNext int
	lastProof              string
	lastProofURL           string

	enrollHeldFor      string
	enrollRestricted   bool
	enrollBadName      bool
	enrollReservedName bool
	enrollUncheckable  bool
	enrollPage         int

	lastLoginRequest   string
	pendingThumbprint  string
	deviceCode         string
	pendingCode        string
	loginOutcome       string
	issuedCredentialID string
	loginLifetime      time.Duration
	refreshTokens      map[string]string
	refreshOutcome     string
	retired            []string
	refreshes          int
	tokens             int
	refreshGate        chan struct{}
	refreshArrivals    int

	refuseRenewNext    int
	renewRefusalCode   string
	enrollGate         chan struct{}
	enrollArrivals     int
	heldSessions       map[string]bool
	renewGate          chan struct{}
	renewAttempts      int
	renewFail          int
	nextLease          time.Duration
	clock              func() time.Time
	refuseKinds        map[string]bool
	deviceAuthFail     int
	deviceAuthHold     bool
	deviceAuthHeld     int
	deviceAuthEnded    int
	revokeGate         chan struct{}
	enrollEmpty2xx     bool
	deviceAuthEmpty2xx bool
	deviceAuthFields   map[string]any
	oauthErrorStatus   int
	devicePolls        int
	devicePollAnswer   func(poll int, w http.ResponseWriter) bool
}

func newFakeBroker(t *testing.T) *fakeBroker {
	f := &fakeBroker{
		enrolled: map[string]string{}, byTP: map[string]string{}, runtimeIDToID: map[string]string{},
		leaseExpiry: map[string]time.Time{}, seen: map[string]bool{}, lease: 900 * time.Second,
		loginOutcome: "issued", loginLifetime: 7 * 24 * time.Hour, refreshTokens: map[string]string{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/enrollments", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.enrollArrivals++
		gate := f.enrollGate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lastAuthorization = r.Header.Get("Authorization")
		f.lastProof, f.lastProofURL = r.Header.Get("Proof"), f.srv.URL+"/v1/enrollments"
		if f.lastProof == "" || f.enrollUnauthorizedNext > 0 {
			if f.enrollUnauthorizedNext > 0 {
				f.enrollUnauthorizedNext--
			}
			writeJSON(w, 401, map[string]string{"code": "LAUNCHER_INVALID", "error": "the launcher credential is not valid"})
			return
		}
		if f.enrollHeldFor != "" {
			writeJSON(w, 403, map[string]string{"code": "MEMBERSHIP_HELD",
				"error": f.enrollHeldFor + "'s credentials are held by Dispatch; they work again when " + f.enrollHeldFor + " signs in to Dispatch, or when Dispatch can confirm " + f.enrollHeldFor + " with Google again"})
			return
		}
		if f.enrollRestricted {
			writeJSON(w, 403, map[string]string{"code": "RESTRICTED_MEMBER_ENROLLS_NOTHING",
				"error": "a restricted member's machine login enrolls no session, and the broker releases no secret to that person's agents: ada@example.com is a restricted member"})
			return
		}
		if f.enrollBadName {
			writeJSON(w, 400, map[string]string{"code": "SESSION_INVALID",
				"error": "an enrolment's session name breaks the broker's rule for one: a session name is printable, carries no whitespace, '*' or '>', and is at most 200 bytes; and it holds no '.', is not takeover and does not open subagent~, since the broker sends that session its receipts through Envoy's listener, which refuses each of those as a target"})
			return
		}
		if f.enrollReservedName {
			writeJSON(w, 400, map[string]string{"code": "SESSION_RESERVED",
				"error": "a session name opening pod/ is the broker's name for a person's pod, which no enrolment states for itself"})
			return
		}
		if f.enrollUncheckable {
			writeJSON(w, 503, map[string]string{"code": "MEMBER_KIND_UNCHECKABLE",
				"error": "whether Dispatch calls ada@example.com a restricted member cannot be read: the broker could not ask Dispatch"})
			return
		}
		if f.enrollPage != 0 {
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(f.enrollPage)
			_, _ = fmt.Fprintf(w, "<html><body><h1>%d %s</h1></body></html>", f.enrollPage, http.StatusText(f.enrollPage))
			return
		}
		if f.failFirst > 0 {
			f.failFirst--
			writeJSON(w, 503, map[string]string{"code": "DATABASE", "error": "postgres unreachable"})
			return
		}
		if f.enrollEmpty2xx {
			writeJSON(w, 200, map[string]string{})
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.posts = append(f.posts, body)
		if kind, _ := body["kind"].(string); f.refuseKinds[kind] {
			writeJSON(w, 400, map[string]string{"code": "INVALID_KIND", "error": `kind must be "box", "host", or "pod"`})
			return
		}
		if sid, _ := body["session_id"].(string); f.heldSessions[sid] {
			writeJSON(w, 403, map[string]string{"code": "SESSION_HELD",
				"error": "the session " + sid + " belongs to another principal; enrol under a name of your own"})
			return
		}
		tp, _ := body["thumbprint"].(string)
		if id, ok := f.byTP[tp]; ok {
			writeJSON(w, 200, map[string]string{"enrollment_id": id, "lease_expires_at": f.leaseExpiry[id].UTC().Format(time.RFC3339Nano)})
			return
		}
		rid, _ := body["runtime_id"].(string)
		if existingID, ok := f.runtimeIDToID[rid]; ok {
			if _, live := f.enrolled[existingID]; live {
				f.conflicts++
				writeJSON(w, 409, map[string]string{"code": "ALREADY_ENROLLED", "error": "this runtime is already enrolled and live"})
				return
			}
		}
		f.next++
		id := fmt.Sprintf("enr-%d", f.next)
		d := f.lease
		if f.nextLease > 0 {
			d, f.nextLease = f.nextLease, 0
		}
		lease := f.now().Add(d)
		f.enrolled[id], f.byTP[tp] = tp, id
		f.leaseExpiry[id] = lease
		f.runtimeIDToID[rid] = id
		writeJSON(w, 201, map[string]string{"enrollment_id": id, "lease_expires_at": lease.UTC().Format(time.RFC3339Nano)})
	})
	mux.HandleFunc("DELETE /v1/enrollments/{id}", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proof") == "" {
			writeJSON(w, 401, map[string]string{"code": "LAUNCHER_INVALID", "error": "no proof presented"})
			return
		}
		f.mu.Lock()
		f.revokeAttempts++
		gate := f.revokeGate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		if f.revokeForbidden[r.PathValue("id")] {
			f.mu.Unlock()
			writeJSON(w, 403, map[string]string{"code": "OPERATOR_MISMATCH", "error": "the enrollment belongs to another operator"})
			return
		}
		if f.revokeNotEnrolling[r.PathValue("id")] {
			f.mu.Unlock()
			writeJSON(w, 403, map[string]string{"code": "NOT_ENROLLING_CREDENTIAL", "error": "only the launcher credential that created this enrollment may revoke it"})
			return
		}
		if f.revokeFailFirst > 0 {
			f.revokeFailFirst--
			f.mu.Unlock()
			writeJSON(w, 503, map[string]string{"code": "DATABASE", "error": "postgres unreachable"})
			return
		}
		firstGate := f.revokeFirstGate
		f.revokeFirstGate = nil
		f.mu.Unlock()
		if firstGate != nil {
			<-firstGate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		f.deletes = append(f.deletes, id)
		if tp, ok := f.enrolled[id]; ok {
			delete(f.byTP, tp)
			delete(f.enrolled, id)
			delete(f.leaseExpiry, id)
			w.WriteHeader(204)
			return
		}
		w.WriteHeader(404)
	})
	mux.HandleFunc("POST /v1/enrollments/{id}/renew", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.renewAttempts++
		gate := f.renewGate
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		id := r.PathValue("id")
		if f.renewFail > 0 {
			f.renewFail--
			writeJSON(w, 503, map[string]string{"code": "DATABASE", "error": "postgres unreachable"})
			return
		}
		if f.refuseRenewNext > 0 {
			f.refuseRenewNext--
			code := f.renewRefusalCode
			if code == "" {
				code = "ENROLLMENT_NOT_LIVE"
			}
			message := "enrollment is not live"
			if code == "PROOF_INVALID" {
				message = "iat outside the proof skew"
			}
			writeJSON(w, 401, map[string]string{"code": code, "error": message})
			return
		}
		v := &proof.Verifier{
			Skew: time.Minute,
			Lookup: func(_ context.Context, eid string) (proof.Enrollment, bool, error) {
				tp, ok := f.enrolled[eid]
				return proof.Enrollment{Thumbprint: tp}, ok, nil
			},
			Replay: func(_ context.Context, jti string, _ time.Time) (bool, error) {
				if f.seen[jti] {
					return false, nil
				}
				f.seen[jti] = true
				return true, nil
			},
		}
		sub, err := v.Verify(r.Context(), r.Header.Get("Proof"), "POST", f.srv.URL+"/v1/enrollments/"+id+"/renew", time.Now())
		switch {
		case errors.Is(err, proof.ErrNotLive):
			writeJSON(w, 401, map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"})
			return
		case err != nil || sub.EnrollmentID != id:
			writeJSON(w, 401, map[string]string{"code": "PROOF_INVALID", "error": "proof invalid"})
			return
		}
		if exp, ok := f.leaseExpiry[id]; ok && !f.now().Before(exp) {
			writeJSON(w, 401, map[string]string{"code": "ENROLLMENT_NOT_LIVE", "error": "enrollment is not live"})
			return
		}
		f.renews++
		lease := f.now().Add(f.lease)
		f.leaseExpiry[id] = lease
		writeJSON(w, 200, map[string]string{"lease_expires_at": lease.UTC().Format(time.RFC3339Nano)})
	})
	mux.HandleFunc("POST /v1/oauth/device_authorization", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		if f.deviceAuthHold {
			f.mu.Unlock()
			_ = r.ParseForm()
			f.mu.Lock()
			f.deviceAuthHeld++
			f.mu.Unlock()
			<-r.Context().Done()
			f.mu.Lock()
			f.deviceAuthEnded++
			f.mu.Unlock()
			return
		}
		defer f.mu.Unlock()
		if f.deviceAuthFail > 0 {
			f.deviceAuthFail--
			writeJSON(w, 503, map[string]string{"code": "DATABASE", "error": "postgres unreachable"})
			return
		}
		if f.deviceAuthEmpty2xx {
			writeJSON(w, 200, map[string]any{})
			return
		}
		_ = r.ParseForm()
		f.lastLoginRequest = r.PostForm.Get("request")
		ro, err := record.VerifyRequestObject(f.lastLoginRequest, f.srv.URL, time.Minute, time.Now())
		if err != nil || r.PostForm.Get("client_id") != oauthwire.ClientID || r.PostForm.Get("dpop_jkt") != ro.Thumbprint {
			writeJSON(w, 400, map[string]string{"error": "invalid_request", "error_description": fmt.Sprintf("REQUEST_INVALID: %v", err)})
			return
		}
		f.pendingThumbprint = ro.Thumbprint
		f.next++
		f.deviceCode = fmt.Sprintf("device-%d", f.next)
		f.pendingCode = fakeConfirmationCode()
		answer := map[string]any{"device_code": f.deviceCode, "user_code": f.pendingCode, "verification_uri": f.srv.URL, "expires_in": 900, "interval": 1}
		for name, value := range f.deviceAuthFields {
			if value == nil {
				delete(answer, name)
			} else {
				answer[name] = value
			}
		}
		writeJSON(w, 200, answer)
	})
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		gate := f.refreshGate
		if r.PostForm.Get("grant_type") == "refresh_token" {
			f.refreshArrivals++
		} else {
			gate = nil
		}
		f.mu.Unlock()
		if gate != nil {
			<-gate
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		oauthError := func(status int, code string) {
			if f.oauthErrorStatus != 0 {
				status = f.oauthErrorStatus
			}
			writeJSON(w, status, map[string]string{"error": code})
		}
		if r.PostForm.Get("client_id") != oauthwire.ClientID {
			oauthError(401, "invalid_client")
			return
		}
		switch r.PostForm.Get("grant_type") {
		case "urn:ietf:params:oauth:grant-type:device_code":
			f.devicePolls++
			if r.PostForm.Get("device_code") != f.deviceCode {
				oauthError(400, "invalid_grant")
				return
			}
			if !dpopProves(r, f.srv.URL+"/v1/oauth/token", f.pendingThumbprint) {
				oauthError(400, "invalid_dpop_proof")
				return
			}
			if f.devicePollAnswer != nil && f.devicePollAnswer(f.devicePolls, w) {
				return
			}
			switch f.loginOutcome {
			case "pending":
				oauthError(400, "authorization_pending")
				return
			case "denied":
				oauthError(http.StatusForbidden, "access_denied")
				return
			case "expired":
				oauthError(400, "expired_token")
				return
			}
			f.next++
			f.issuedCredentialID = fmt.Sprintf("lcred-%d", f.next)
			f.deviceCode = ""
			f.writeTokens(w, f.issuedCredentialID)
		case "refresh_token":
			id, ok := f.refreshTokens[r.PostForm.Get("refresh_token")]
			if !ok || !dpopProves(r, f.srv.URL+"/v1/oauth/token", f.pendingThumbprint) {
				oauthError(400, "invalid_grant")
				return
			}
			f.refreshes++
			switch f.refreshOutcome {
			case "invalid_grant":
				oauthError(400, "invalid_grant")
				return
			case "unavailable":
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			case "rate_limited":
				w.Header().Set("Retry-After", "1")
				oauthError(http.StatusTooManyRequests, "invalid_request")
				return
			case "no_refresh_token":
				answer := map[string]any{"acc" + "ess_token": "access-bare", "token_type": "DPoP", "expires_in": 900,
					"credential_id": id, "credential_expires_at": f.now().Add(f.loginLifetime).UTC().Format(time.RFC3339)}
				writeJSON(w, 200, answer)
				return
			}
			delete(f.refreshTokens, r.PostForm.Get("refresh_token"))
			f.writeTokens(w, id)
		default:
			oauthError(400, "unsupported_grant_type")
		}
	})
	mux.HandleFunc("POST /v1/operator/machines/{id}/retire", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.Header.Get("Proof") == "" {
			writeJSON(w, 401, map[string]string{"code": "LAUNCHER_INVALID", "error": "no proof presented"})
			return
		}
		f.retired = append(f.retired, r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	f.srv = httptest.NewUnstartedServer(mux)
	f.srv.Start()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeBroker) writeTokens(w http.ResponseWriter, credentialID string) {
	f.tokens++
	refresh := fmt.Sprintf("refresh-%d", f.tokens)
	f.refreshTokens[refresh] = credentialID
	answer := map[string]any{
		"access_token": fmt.Sprintf("access-%d", f.tokens), "token_type": "DPoP", "expires_in": 900,
		"refresh_token": refresh, "credential_id": credentialID,
	}
	if f.loginLifetime != 0 {
		answer["credential_expires_at"] = f.now().Add(f.loginLifetime).UTC().Format(time.RFC3339)
	}
	writeJSON(w, 200, answer)
}

func dpopProves(r *http.Request, htu, thumbprint string) bool {
	sig, err := jose.ParseSigned(r.Header.Get("DPoP"), []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || sig.Signatures[0].Protected.JSONWebKey == nil {
		return false
	}
	jwk := sig.Signatures[0].Protected.JSONWebKey
	payload, err := sig.Verify(jwk)
	if err != nil {
		return false
	}
	sum, err := jwk.Thumbprint(crypto.SHA256)
	if err != nil || base64.RawURLEncoding.EncodeToString(sum) != thumbprint {
		return false
	}
	var c struct {
		HTM string `json:"htm"`
		HTU string `json:"htu"`
	}
	return json.Unmarshal(payload, &c) == nil && c.HTM == http.MethodPost && c.HTU == htu
}

func fakeConfirmationCode() string {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		panic(err)
	}
	code := make([]byte, 8)
	for i, v := range raw {
		code[i] = alphabet[int(v)%len(alphabet)]
	}
	return string(code[:4]) + "-" + string(code[4:])
}

func (f *fakeBroker) lastProofSubject(t *testing.T) proof.Subject {
	t.Helper()
	f.mu.Lock()
	compact, url, launcherID, thumbprint := f.lastProof, f.lastProofURL, f.issuedCredentialID, f.pendingThumbprint
	f.mu.Unlock()
	if compact == "" {
		t.Fatal("no Proof header was recorded")
	}
	v := &proof.Verifier{
		Skew: time.Minute,
		LookupLauncher: func(_ context.Context, id string) (string, bool, error) {
			if id != launcherID {
				return "", false, nil
			}
			return thumbprint, true, nil
		},
		Replay: func(_ context.Context, _ string, _ time.Time) (bool, error) { return true, nil },
	}
	sub, err := v.Verify(context.Background(), compact, http.MethodPost, url, time.Now())
	if err != nil {
		t.Fatalf("verify proof: %v", err)
	}
	return sub
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeBroker) snapshot() (posts []map[string]any, deletes []string, renews int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.posts...), append([]string(nil), f.deletes...), f.renews
}

func (f *fakeBroker) now() time.Time {
	if f.clock != nil {
		return f.clock()
	}
	return time.Now()
}

func operatorFile(t *testing.T, operator string) string {
	t.Helper()
	dir := t.TempDir()
	of := filepath.Join(dir, "operator")
	if err := os.WriteFile(of, []byte(operator+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return of
}

func machineFilePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "agent-secrets", "machine.json")
}

func loggedInBroker(t *testing.T, f *fakeBroker, operator string, tune ...func(*Broker)) *Broker {
	t.Helper()
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, operator), MachineFile: machineFilePath(t), HTTP: f.srv.Client()}
	for _, apply := range tune {
		apply(b)
	}
	if b.Clock == nil {
		b.Clock = clocktest.New(time.Now())
	}
	t.Cleanup(b.Close)
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatalf("login: %v", err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	return b
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	waitUpTo(t, cond, "the condition the row waits on")
}

func fireArmedAt(t *testing.T, fake *clocktest.Fake, at time.Time, what string) {
	t.Helper()
	fake.AwaitArmedAt(t, what, at)
	fake.Set(at)
}

func moveTo(fake *clocktest.Fake, at time.Time) []time.Time {
	armed, _ := fake.SetWhen(func(time.Time, []time.Time) (time.Time, bool) { return at, true })
	var left []time.Time
	for _, deadline := range armed {
		if deadline.After(at) {
			left = append(left, deadline)
		}
	}
	return left
}

func awaitOnFake(t *testing.T, fake *clocktest.Fake, what string, before []time.Time, expected func(at time.Time) bool, done func() (string, bool)) string {
	t.Helper()
	left := make(map[int64]int, len(before))
	for _, at := range before {
		left[at.UnixNano()]++
	}
	return testwait.Until(t, what, func() (string, bool) {
		armed := fake.Armed()
		reading, held := done()
		if held {
			return reading, true
		}
		seen := make(map[int64]int, len(armed))
		var unfired []time.Time
		for _, at := range armed {
			key := at.UnixNano()
			seen[key]++
			if seen[key] > left[key] && (expected == nil || !expected(at)) {
				unfired = append(unfired, at)
			}
		}
		if len(unfired) > 0 {
			t.Fatalf("waiting for %s: the code armed a wait on the fake clock, due at %v, that nothing in this row fires, while %s; pending on the fake: %v; the fake at %v",
				what, unfired, reading, armed, fake.Now())
		}
		return reading, false
	})
}

const fakeBrokerPollInterval = time.Second

func fireFirstPoll(t *testing.T, b *Broker) {
	t.Helper()
	fireFirstPollAfter(t, b, fakeBrokerPollInterval)
}

func fireFirstPollAfter(t *testing.T, b *Broker, interval time.Duration) {
	t.Helper()
	fake, ok := b.Clock.(*clocktest.Fake)
	if !ok {
		return
	}
	at := fake.Now().Add(interval)
	fake.AwaitArmedAt(t, "the login's first token poll, the "+interval.String()+" interval its broker names", at)
	before := moveTo(fake, at)
	noLoginWait := func(deadline time.Time) bool { return !deadline.Before(at.Add(deviceCodeLifetimeBound)) }
	awaitOnFake(t, fake, "the login's first token poll to settle the login", before, noLoginWait, func() (string, bool) {
		ls := b.login.Load()
		return fmt.Sprintf("the login reads %q, reason %q", ls.State, ls.Reason), ls.State != "pending"
	})
}

const deviceCodeLifetimeBound = time.Hour

func TestLoginHoldsTheKeyAndEnrollSignsLauncherProofs(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: clocktest.New(time.Now())}
	t.Cleanup(b.Close)
	code, err := b.Login(context.Background(), "example-host-devbox")
	if err != nil || !regexp.MustCompile(`^[A-Z2-9]{4}-[A-Z2-9]{4}$`).MatchString(code) {
		t.Fatalf("code %q err %v", code, err)
	}
	ro, err := record.VerifyRequestObject(f.lastLoginRequest, f.srv.URL, time.Minute, time.Now())
	if err != nil || ro.LoginHint != "ada@example.com" || ro.Details[0].Type != "launcher_credential" || ro.Details[0].Identifier != "example-host-devbox" {
		t.Fatalf("request object: %+v %v", ro, err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	sess, _ := newSession(1234, 77, "h:1234:77", "", nil, nil)
	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err != nil {
		t.Fatal(err)
	}
	if f.lastAuthorization != "" {
		t.Fatalf("a bearer header was sent: %q", f.lastAuthorization)
	}
	sub := f.lastProofSubject(t)
	if sub.LauncherID != f.issuedCredentialID {
		t.Fatalf("proof lid %q, want %q", sub.LauncherID, f.issuedCredentialID)
	}
}

func TestNoCredentialAndExpiredCredentialBothNameTheLoginCommand(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	home := t.TempDir()
	t.Setenv("HOME", home)
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: clocktest.New(time.Now())}
	t.Cleanup(b.Close)
	sess, _ := newSession(1, 1, "h:1:1", "", nil, nil)

	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err == nil || !strings.Contains(err.Error(), "agent-secrets machine login") {
		t.Fatalf("no credential yet: expected the remedy in the error, got %v", err)
	}

	if _, err := b.Login(context.Background(), "example-host-devbox"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "issued" })
	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err != nil {
		t.Fatalf("a fresh credential must enroll: %v", err)
	}

	f.mu.Lock()
	f.enrollUnauthorizedNext = 1
	f.mu.Unlock()
	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err == nil || !strings.Contains(err.Error(), "agent-secrets machine login") {
		t.Fatalf("expired credential: expected the remedy in the error, got %v", err)
	}
	if b.cred.Load() != nil {
		t.Fatal("a 401 LAUNCHER_INVALID must clear the credential")
	}
	if _, _, err := b.EnrollIdentity(context.Background(), sess.identity()); err == nil || !strings.Contains(err.Error(), "agent-secrets machine login") {
		t.Fatalf("cleared credential: expected the remedy again, got %v", err)
	}
	if _, err := LoadMachineFile(b.MachineFile); err != nil {
		t.Fatalf("a 401 LAUNCHER_INVALID must keep the machine file: %v", err)
	}

	files := 0
	if err := filepath.WalkDir(home, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			files++
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if files != 0 {
		t.Fatalf("nothing but the machine file may be written; found %d file(s) under HOME", files)
	}
}

func TestALateRejectionOfAnOldCredentialLeavesTheNewLoginAlone(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	old := b.cred.Load()
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.cred.Load() != old && b.LoginStatus().State == "issued" })
	fresh := b.cred.Load()

	rejected := &BrokerError{Status: http.StatusUnauthorized, Code: "LAUNCHER_INVALID", Message: "the launcher credential is not valid"}
	if err := b.clearOnInvalid(context.Background(), old, rejected); err != rejected {
		t.Fatalf("a rejection of a replaced credential reached its caller as %v; want the broker's refusal as it came", err)
	}
	if b.cred.Load() != fresh || b.LoginStatus().State != "issued" {
		t.Fatalf("a late rejection of the replaced credential changed the new login: cred replaced %v, state %q", b.cred.Load() != fresh, b.LoginStatus().State)
	}

	if err := b.clearOnInvalid(context.Background(), fresh, rejected); !errors.Is(err, errNoCredential) {
		t.Fatal(err)
	}
	if b.cred.Load() != nil || b.LoginStatus().State == "issued" {
		t.Fatalf("rejecting the installed credential must clear it and end its login: state %q", b.LoginStatus().State)
	}
}

// If this test fails because it is brittle, delete it.
func TestLoginStatusReadsARefusalWithTheClearThatCausedIt(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	held := b.cred.Load()
	f.mu.Lock()
	f.loginOutcome = "denied"
	f.mu.Unlock()
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "denied" })
	read := make(chan loginState, 1)
	reader := make(chan uint64, 1)
	b.testClearHook = func() {
		go func() {
			reader <- goroutinetest.ID()
			read <- b.LoginStatus()
		}()
		id := testwait.Receive(t, "the login-status reader to start", reader)
		testwait.Until(t, "the login-status read to wait on stateMu while the drop holds the state", func() (string, bool) {
			select {
			case got := <-read:
				t.Fatalf("a login-status read answered while the drop held the state: %+v; it must wait for the drop's record of why", got)
			default:
			}
			trace, state := goroutineState(id)
			return trace, state == "sync.Mutex.Lock" && strings.Contains(trace, ".(*Broker).LoginStatus(")
		})
	}
	rejected := &BrokerError{Status: http.StatusUnauthorized, Code: "LAUNCHER_INVALID", Message: "the launcher credential is not valid"}
	if err := b.clearOnInvalid(context.Background(), held, rejected); !errors.Is(err, errNoCredential) {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the login-status read the drop held, once the drop let the state go", read); got.State != "expired" || !got.Refused || got.CredentialHeld {
		t.Fatalf("login-status read as the credential was refused after a denied re-login: %+v, want expired, refused, no credential", got)
	}
}

func TestALoginPendingWhenTheCredentialIsRefusedReportsItsOwnOutcome(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	held := b.cred.Load()
	f.mu.Lock()
	f.loginOutcome = "pending"
	pollsBefore := f.devicePolls
	f.mu.Unlock()
	if _, err := b.Login(context.Background(), "helper-host"); err != nil {
		t.Fatal(err)
	}
	rejected := &BrokerError{Status: http.StatusUnauthorized, Code: "LAUNCHER_INVALID", Message: "the launcher credential is not valid"}
	if err := b.clearOnInvalid(context.Background(), held, rejected); !errors.Is(err, errNoCredential) {
		t.Fatal(err)
	}
	if got := b.LoginStatus(); got.State != "pending" || !got.Refused || got.CredentialHeld {
		t.Fatalf("a re-login pending when the credential was refused: %+v, want pending, refused, no credential", got)
	}
	f.mu.Lock()
	f.loginOutcome = "denied"
	f.mu.Unlock()
	fireFirstPoll(t, b)
	if got := b.LoginStatus(); got.State != "denied" || got.Refused || got.CredentialHeld {
		t.Fatalf("that re-login once denied: %+v, want denied, not refused, no credential", got)
	}
	f.mu.Lock()
	polls := f.devicePolls - pollsBefore
	f.mu.Unlock()
	if polls != 1 {
		t.Fatalf("the re-login polled the token endpoint %d times; want the one poll the row fires once it has set denied", polls)
	}
}

func TestDeniedAndExpiredLoginsSurfaceTheirState(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := &Broker{URL: cipheraddr.New(f.srv.URL), OperatorFile: operatorFile(t, "ada@example.com"), MachineFile: machineFilePath(t), HTTP: f.srv.Client(), Clock: clocktest.New(time.Now())}
	t.Cleanup(b.Close)

	f.mu.Lock()
	f.loginOutcome = "denied"
	f.mu.Unlock()
	if _, err := b.Login(context.Background(), "host-a"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "denied" })
	ro1, err := record.VerifyRequestObject(f.lastLoginRequest, f.srv.URL, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	f.mu.Lock()
	f.loginOutcome = "expired"
	f.mu.Unlock()
	if _, err := b.Login(context.Background(), "host-b"); err != nil {
		t.Fatal(err)
	}
	fireFirstPoll(t, b)
	waitFor(t, func() bool { return b.LoginStatus().State == "expired" })
	if b.LoginStatus().Refused {
		t.Fatal("a pending login nobody approved in time is expired, not a refused credential")
	}
	ro2, err := record.VerifyRequestObject(f.lastLoginRequest, f.srv.URL, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if ro1.Thumbprint == ro2.Thumbprint {
		t.Fatalf("a second login must start with a fresh key: same thumbprint %q", ro1.Thumbprint)
	}
	if b.cred.Load() != nil {
		t.Fatal("a denied or expired login must never install a credential")
	}
}

func TestEnrollSendsKindSessionAndAcceptsBothStatuses(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	leases := clocktest.New(time.Now())
	f.mu.Lock()
	f.clock = leases.Now
	granted := leases.Now().Add(f.lease)
	f.mu.Unlock()
	sess, _ := newSession(1234, 77, "example-host-devbox:1234:77", "", nil, nil)
	id, lease, err := b.EnrollIdentity(context.Background(), sess.identity())
	if err != nil || id == "" || !lease.Equal(granted) {
		t.Fatalf("enroll: %q %v %v; want the lease the broker granted, %s", id, lease, err, granted)
	}
	posts, _, _ := f.snapshot()
	post := posts[0]
	if post["kind"] != "session" || post["runtime_id"] != "example-host-devbox:1234:77" || post["operator"] != "ada@example.com" ||
		post["thumbprint"] != sess.identity().Thumbprint || post["approver"] != nil ||
		post["session_id"] != nil || post["pod_token"] != nil {
		t.Fatalf("enroll body: %+v", post)
	}
	again, _, err := b.EnrollIdentity(context.Background(), sess.identity())
	if err != nil || again != id {
		t.Fatalf("a repeat enroll must return the same enrollment (200): %q %v", again, err)
	}
}

func TestRenewSignsWithTheSessionKeyAndRevokeIsIdempotent(t *testing.T) {
	t.Parallel()
	f := newFakeBroker(t)
	b := loggedInBroker(t, f, "ada@example.com")
	sess, _ := newSession(1, 1, "h:1:1", "", nil, nil)
	id, _, err := b.EnrollIdentity(context.Background(), sess.identity())
	if err != nil {
		t.Fatal(err)
	}
	sess.setEnrolledAt(id, sess.identity().Generation)
	if _, _, err := b.Renew(context.Background(), sess); err != nil {
		t.Fatalf("renew: %v", err)
	}
	if _, _, renews := f.snapshot(); renews != 1 {
		t.Fatalf("renews %d", renews)
	}
	if err := b.Revoke(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := b.Revoke(context.Background(), id); err != nil {
		t.Fatalf("a second revoke (404) is done, not an error: %v", err)
	}
	_, _, err = b.Renew(context.Background(), sess)
	var be *BrokerError
	if !errors.As(err, &be) || be.Status != 401 {
		t.Fatalf("renew after revoke must be 401: %v", err)
	}
}

func TestABrokerErrorNamesOnlyTheFieldsItHas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err  BrokerError
		want string
	}{
		{BrokerError{Status: 502}, "broker 502"},
		{BrokerError{Status: 502, Code: "DATABASE"}, "broker 502 DATABASE"},
		{BrokerError{Status: 502, Message: "postgres unreachable"}, "broker 502: postgres unreachable"},
		{BrokerError{Status: 403, Code: "SESSION_HELD", Message: "the session s belongs to another principal"},
			"broker 403 SESSION_HELD: the session s belongs to another principal"},
	} {
		if got := tc.err.Error(); got != tc.want {
			t.Errorf("BrokerError%+v: %q; want %q", tc.err, got, tc.want)
		}
	}
}

func TestASaveAfterTheBrokerClosesWritesNothing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	b := &Broker{MachineFile: filepath.Join(dir, "machine.json")}
	b.Close()
	if err := b.saveFile(testMachineFile(t, "cred-1", "refresh-1")); err != nil {
		t.Fatalf("a save after Close: %v; want nil, since it writes nothing", err)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("a save after Close wrote into the directory: %v %v", entries, err)
	}
}
