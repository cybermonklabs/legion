package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type loginBroker struct {
	server       *httptest.Server
	mu           sync.Mutex
	sessions     []string
	forms        []url.Values
	enrollments  int
	live         string
	settings     map[string]any
	enrollmentID string
	refusal      *loginRefusal
	rereadAnswer func(name string) Reread
	rereads      []string
}

type loginRefusal struct {
	status int
	body   map[string]any
}

type loginTrade http.HandlerFunc

func newLoginBroker(t *testing.T, script ...loginTrade) *loginBroker {
	t.Helper()
	b := &loginBroker{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		if got := r.UserAgent(); got != brokerUserAgent {
			t.Errorf("token exchange User-Agent = %q, want %q", got, brokerUserAgent)
		}
		if err := r.ParseForm(); err != nil {
			t.Errorf("the trade's body did not parse: %v", err)
		}
		b.mu.Lock()
		at := len(b.forms)
		b.sessions = append(b.sessions, r.PostForm.Get("session"))
		b.forms = append(b.forms, r.PostForm)
		refusal := b.refusal
		b.mu.Unlock()
		if refusal != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(refusal.status)
			_ = json.NewEncoder(w).Encode(refusal.body)
			return
		}
		if len(script) == 0 {
			loginTokenAnswer(nil)(w, r)
		} else if at < len(script) {
			script[at](w, r)
		} else {
			t.Errorf("unexpected trade %d after the script's %d answers", at+1, len(script))
			http.Error(w, "unexpected trade", http.StatusBadRequest)
		}
	})
	mux.HandleFunc("GET /v1/settings", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		settings := b.settings
		b.mu.Unlock()
		if settings == nil {
			http.NotFound(w, r)
			return
		}
		writeLoginJSON(w, settings)
	})
	mux.HandleFunc("POST /v1/enrollments", func(w http.ResponseWriter, _ *http.Request) {
		b.mu.Lock()
		b.enrollments++
		b.live = fmt.Sprintf("enrollment-%d", b.enrollments)
		if b.enrollmentID != "" {
			b.live = b.enrollmentID
		}
		id := b.live
		b.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		writeLoginJSON(w, map[string]any{"enrollment_id": id})
	})
	mux.HandleFunc("GET /v1/enrollments/self", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		live := b.live
		b.mu.Unlock()
		if proofEnrollment(t, r) != live {
			w.WriteHeader(http.StatusUnauthorized)
			writeLoginJSON(w, map[string]any{"code": "PROOF_INVALID", "error": "proof invalid: not live"})
			return
		}
		writeLoginJSON(w, map[string]any{"enrollment_id": live, "runtime_id": "this-box", "grants": []any{}})
	})
	mux.HandleFunc("POST /v1/secrets/{name}/reread", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		answer, live := b.rereadAnswer, b.live
		b.mu.Unlock()
		if answer == nil {
			http.NotFound(w, r)
			return
		}
		enrollment := ""
		if r.Header.Get("Proof") != "" {
			enrollment = proofEnrollment(t, r)
		}
		b.mu.Lock()
		b.rereads = append(b.rereads, enrollment)
		b.mu.Unlock()
		switch {
		case enrollment == "":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_, _ = w.Write([]byte(`{"accepted":true}` + "\n"))
		case enrollment != live:
			w.WriteHeader(http.StatusUnauthorized)
			writeLoginJSON(w, map[string]any{"code": "PROOF_INVALID", "error": "proof invalid: not live"})
		default:
			reread := answer(r.PathValue("name"))
			writeLoginJSON(w, map[string]any{"name": reread.Name, "served": reread.Served, "reason": reread.Reason, "type": reread.Type})
		}
	})
	b.server = httptest.NewServer(mux)
	t.Cleanup(b.server.Close)
	return b
}

func (b *loginBroker) lapse() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.live = ""
}

func (b *loginBroker) refuseTrades(status int, body map[string]any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refusal = &loginRefusal{status: status, body: body}
}

func (b *loginBroker) liveEnrollment() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.live
}

func (b *loginBroker) rereadEnrollments() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.rereads...)
}

func proofEnrollment(t *testing.T, r *http.Request) string {
	t.Helper()
	parts := strings.Split(r.Header.Get("Proof"), ".")
	if len(parts) != 3 {
		t.Fatalf("the request carries no session proof: %q", r.Header.Get("Proof"))
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("decode the proof's claims: %v", err)
	}
	var claims struct {
		EnrollmentID string `json:"eid"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatalf("read the proof's claims: %v", err)
	}
	return claims.EnrollmentID
}

func (b *loginBroker) tradedSessions() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.sessions...)
}

func loginTokenAnswer(extra map[string]any) loginTrade {
	return func(w http.ResponseWriter, _ *http.Request) {
		body := map[string]any{
			"access_token": "access" + "-token", "token_type": "DPoP", "expires_in": 3600,
			"credential_id": "credential-1", "credential_expires_at": "2099-01-01T00:00:00Z",
		}
		for key, value := range extra {
			body[key] = value
		}
		writeLoginJSON(w, body)
	}
}

func writeLoginJSON(w http.ResponseWriter, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

var userCodeLine = regexp.MustCompile(`type the code (\S+)`)

type approvingWriter struct {
	t      *testing.T
	issuer *oidctest.Issuer
	buf    bytes.Buffer
}

func (w *approvingWriter) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	if match := userCodeLine.FindStringSubmatch(w.buf.String()); match != nil {
		if approveErr := w.issuer.ApproveDeviceCode(match[1]); approveErr != nil {
			w.t.Errorf("the person types the code in: %v", approveErr)
		}
		w.buf.Reset()
	}
	return n, err
}

func forceMetadataMachine(t *testing.T) {
	t.Helper()
	t.Setenv(cipherclient.IdentityVar, cipherclient.IdentityMetadata)
	t.Setenv(cipherclient.MachineAudienceVar, "agent-secrets-vm")
	gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")
}

func TestLoginTradesUnderThePersonsOwnSessionName(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	const person = "ada@example.com"
	for _, machineSession := range []string{"", "machine-of-this-box"} {
		name := "with AGENT_SECRETS_SESSION unset"
		if machineSession != "" {
			name = "with AGENT_SECRETS_SESSION naming this machine's own session"
		}
		t.Run(name, func(t *testing.T) {
			broker := newLoginBroker(t)
			issuer := loginIssuer(t, person)
			keyDir := t.TempDir()
			t.Setenv("AGENT_SECRETS_KEY_DIR", keyDir)
			t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
			t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
			t.Setenv(cipherclient.SessionVar, machineSession)
			forceMetadataMachine(t)

			stderr := &approvingWriter{t: t, issuer: issuer}
			if err := login(context.Background(), io.Discard, stderr, false); err != nil {
				t.Fatalf("login: %v", err)
			}

			records, err := cipherclient.SignIns(os.Getenv).List()
			if err != nil || len(records) != 1 {
				t.Fatalf("the sign-ins login kept = %+v, %v; want the one it just made", records, err)
			}
			want := cipherclient.SessionFor(records[0])
			traded := broker.tradedSessions()
			if len(traded) != 1 || traded[0] != want {
				t.Fatalf("login traded under %q; want %q, the name every later trade of this sign-in asks under", traded, want)
			}
			if machineSession != "" && strings.Contains(traded[0], machineSession) {
				t.Fatalf("login traded under %q, which carries this machine's own session name: that name belongs to google:<account>", traded[0])
			}
		})
	}
}

func TestASignInWhoseLeaseLapsedRegistersItselfAgain(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	const person = "ada@example.com"
	broker := newLoginBroker(t)
	issuer := loginIssuer(t, person)
	keyDir := t.TempDir()
	t.Setenv("AGENT_SECRETS_KEY_DIR", keyDir)
	t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
	t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
	t.Setenv(cipherclient.SessionVar, "")
	forceMetadataMachine(t)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", filepath.Join(t.TempDir(), "absent.sock"))

	signInForTest(t, issuer)
	store := cipherclient.SignIns(os.Getenv)
	first, err := store.Choose("")
	if err != nil {
		t.Fatalf("the sign-in setup kept: %v", err)
	}
	broker.lapse()

	_, signer, err := selectSigner(keyDir, io.Discard, true)
	if err != nil {
		t.Fatalf("selectSigner after the lease lapsed: %v", err)
	}
	if _, _, err := newClient(cipheraddr.New(broker.server.URL)).Self(context.Background(), signer); err != nil {
		t.Fatalf("a call on a lapsed sign-in = %v; want the session registered again and the call answered", err)
	}

	kept, err := store.Choose("")
	if err != nil {
		t.Fatalf("the sign-in after the re-registration: %v", err)
	}
	switch {
	case kept.EnrollmentID == first.EnrollmentID:
		t.Fatalf("the record still names %s, the enrollment the broker no longer holds", kept.EnrollmentID)
	case kept.EnrollmentID != broker.liveEnrollment():
		t.Fatalf("the record names %s; want %s, the enrollment the broker now holds", kept.EnrollmentID, broker.liveEnrollment())
	case kept.Thumbprint != first.Thumbprint:
		t.Fatalf("the box key changed from %s to %s; want the same key, so the person's list keeps one sign-in for this box", first.Thumbprint, kept.Thumbprint)
	}
	if records, err := store.List(); err != nil || len(records) != 1 {
		t.Fatalf("the box holds %+v, %v; want the one sign-in it started with", records, err)
	}
}

func TestAnOlderEnrollmentCannotReplaceANewerLogin(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	const person = "ada@example.com"
	entered, resume := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(resume) })
	defer unblock()
	broker := newLoginBroker(t, loginTokenAnswer(nil), func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-resume:
			loginTokenAnswer(nil)(w, r)
		case <-r.Context().Done():
		}
	}, loginTokenAnswer(nil))
	issuer := loginIssuer(t, person)
	t.Setenv("HOME", t.TempDir())
	t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
	t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
	forceMetadataMachine(t)
	ctx := testwait.Context(t)
	forSignIn := func() cipherclient.SignInRecord {
		t.Helper()
		if err := login(ctx, io.Discard, &approvingWriter{t: t, issuer: issuer}, false); err != nil {
			t.Fatal("inert device login failed")
		}
		record, err := cipherclient.SignIns(os.Getenv).Choose(person)
		if err != nil {
			t.Fatal("the completed device login did not leave a selected record")
		}
		return record
	}
	first := forSignIn()
	key, err := first.Key()
	if err != nil {
		t.Fatal("the earlier synthetic sign-in did not have a usable key")
	}
	finished := make(chan error, 1)
	go func() {
		_, err := registerSignInSession(ctx, brokerBaseURL(), cipherclient.SignIns(homeGetenv), first, key, false)
		finished <- err
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("the earlier enrollment never reached the paused exchange")
	}
	newer := forSignIn()
	if newer.BoxKey == first.BoxKey || newer.EnrollmentID == first.EnrollmentID {
		t.Fatal("the newer login did not commit a distinct key and enrollment")
	}
	unblock()
	select {
	case err := <-finished:
		if err == nil {
			t.Error("the enrollment captured before the newer login reported success")
		}
	case <-ctx.Done():
		t.Fatal("the earlier enrollment did not finish after its exchange was released")
	}
	kept, err := cipherclient.SignIns(os.Getenv).Choose(person)
	if err != nil || kept.BoxKey != newer.BoxKey || kept.EnrollmentID != newer.EnrollmentID {
		t.Error("the newer login's exact key and enrollment did not survive")
	}
}

func TestAnIdentityBindingRejectsChangedBrokerOrSignInBeforeTheGrant(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	const person = "ada@example.com"
	var calls, grants atomic.Int64
	var changeEnrollment atomic.Bool
	store := cipherclient.SignInStore{Dir: filepath.Join(t.TempDir(), "signins")}
	refuse := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == http.MethodGet && r.URL.Path == "/v1/enrollments/self" {
			if changeEnrollment.Swap(false) {
				current, err := store.Choose(person)
				if err == nil {
					_, err = store.UpdateEnrollment(current, "enrollment-from-another-command")
				}
				if err != nil {
					t.Errorf("replace the enrollment during the liveness read: %v", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
			fmt.Fprint(w, `{}`)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/requests" {
			grants.Add(1)
		}
		http.Error(w, "this test refuses every request", http.StatusForbidden)
	})
	first, second := httptest.NewServer(refuse), httptest.NewServer(refuse)
	t.Cleanup(first.Close)
	t.Cleanup(second.Close)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AGENT_SECRETS_KEY_DIR", t.TempDir())
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", filepath.Join(t.TempDir(), "absent.sock"))
	t.Setenv(cipherclient.BrokerURLVar, first.URL)
	t.Setenv(cipherclient.PersonVar, person)
	t.Setenv(cipherclient.SignInDirVar, store.Dir)
	t.Setenv(cipherclient.SignInClientIDVar, "")
	t.Setenv(cipherclient.SignInClientSecretFileVar, "")
	t.Cleanup(func() { clientConfig = nil })
	write := func(enrollment string) {
		t.Helper()
		key, err := proof.NewKey()
		if err != nil {
			t.Fatal("could not make a synthetic box key")
		}
		if err := store.Write(cipherclient.SignInRecord{
			Person: person, BoxKey: string(keyPEM(key)), RefreshToken: "synthetic", EnrollmentID: enrollment,
		}); err != nil {
			t.Fatal("could not store the synthetic sign-in")
		}
	}
	write("first-enrollment")
	selectedBinding := func() string {
		t.Helper()
		var out bytes.Buffer
		if code := run([]string{"identity", "--source", "--binding"}, &out, io.Discard); code != 0 {
			t.Fatalf("identity binding exited %d", code)
		}
		var report identityBindingReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil || report.Source != "sign-in" || report.SignIn == nil {
			t.Fatal("identity did not report the selected sign-in")
		}
		return strings.Join([]string{report.Broker, report.Source, report.SignIn.Revision}, ":")
	}
	binding := selectedBinding()
	if got := calls.Load(); got != 1 || grants.Load() != 0 {
		t.Fatalf("bound discovery did not make exactly one liveness read and zero grants: calls %d, grants %d", got, grants.Load())
	}
	refuseBound := func(reason string) {
		t.Helper()
		var out, stderr bytes.Buffer
		before := calls.Load()
		code := run([]string{"FIXTURE", "--identity-binding", binding, "--", os.Args[0]}, &out, &stderr)
		if code == 0 || out.Len() != 0 || calls.Load() != before || !strings.Contains(stderr.String(), reason) {
			t.Fatalf("changed identity refusal for reason %q: exit %d, additional calls %d, stderr %q", reason, code, calls.Load()-before, stderr.String())
		}
	}
	const changedSignIn = "agent-secrets: the selected sign-in changed\n"
	t.Setenv(cipherclient.BrokerURLVar, second.URL)
	refuseBound("the selected broker changed before the broker request")
	t.Setenv(cipherclient.BrokerURLVar, first.URL)
	write("second-enrollment")
	refuseBound(changedSignIn)
	var out bytes.Buffer
	code := run([]string{"FIXTURE", "--identity-binding", selectedBinding(), "--", os.Args[0]}, &out, io.Discard)
	if code == 0 || out.Len() != 0 || grants.Load() != 1 {
		t.Fatalf("the current binding did not reach the broker and return its refusal: exit %d, grants %d", code, grants.Load())
	}

	binding = selectedBinding()
	changeEnrollment.Store(true)
	before := calls.Load()
	var stderr bytes.Buffer
	code = run([]string{"FIXTURE", "--identity-binding", binding, "--", os.Args[0]}, &out, &stderr)
	if code == 0 || out.Len() != 0 || calls.Load() != before+1 || grants.Load() != 1 ||
		!strings.Contains(stderr.String(), changedSignIn) {
		t.Fatalf("an enrollment replaced during liveness checking was not refused as expected: exit %d, additional calls %d, stderr %q", code, calls.Load()-before, stderr.String())
	}
}

func TestASignInRegisteredAgainOnTheWaySaysItCannotBeKeptRenewed(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	const person = "ada@example.com"
	broker := newLoginBroker(t)
	issuer := loginIssuer(t, person)
	keyDir := t.TempDir()
	t.Setenv("AGENT_SECRETS_KEY_DIR", keyDir)
	t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
	t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
	t.Setenv(cipherclient.SessionVar, "")
	forceMetadataMachine(t)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", filepath.Join(t.TempDir(), "absent.sock"))
	signInForTest(t, issuer)
	store := cipherclient.SignIns(os.Getenv)
	if err := os.WriteFile(store.RenewalDir(person), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	broker.lapse()

	var stderr strings.Builder
	_, signer, err := selectSigner(keyDir, &stderr, true)
	if err != nil {
		t.Fatalf("selectSigner after the lease lapsed: %v", err)
	}
	if _, _, err := newClient(cipheraddr.New(broker.server.URL)).Self(context.Background(), signer); err != nil {
		t.Fatalf("a call on a lapsed sign-in = %v; want the session registered again and the call answered", err)
	}
	want := "agent-secrets: " + person + "'s sign-in enrollment is not kept renewed ("
	if got := strings.Count(stderr.String(), want); got != 2 {
		t.Fatalf("stderr %q holds %d lines %q…; want 2, one for each enrollment the command kept", stderr.String(), got, want)
	}
}

func TestARenewersTradeIsTheRegistrationsTrade(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	const person = "ada@example.com"
	broker := newLoginBroker(t)
	issuer := loginIssuer(t, person)
	t.Setenv("AGENT_SECRETS_KEY_DIR", t.TempDir())
	t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
	t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
	t.Setenv(cipherclient.SessionVar, "")
	forceMetadataMachine(t)
	signInForTest(t, issuer)
	record, err := cipherclient.SignIns(os.Getenv).Choose("")
	if err != nil {
		t.Fatal(err)
	}
	key, err := record.Key()
	if err != nil {
		t.Fatal(err)
	}
	trade := tradeForRenewal(cipheraddr.New(broker.server.URL))
	expires, err := trade(context.Background(), record, key)
	if want := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC); err != nil || !expires.Equal(want) {
		t.Fatalf("the renewer's trade = %s, %v; want the credential's expiry the broker answered, %s", expires, err, want)
	}
	want := cipherclient.SessionFor(record)
	if traded := broker.tradedSessions(); len(traded) != 2 || traded[1] != want {
		t.Fatalf("the broker was traded under %q; want the registration's trade and the renewer's, with the latter under %q", traded, want)
	}

	t.Setenv(cipherclient.SignInClientIDVar, "")
	t.Setenv(cipherclient.SignInClientSecretFileVar, "")
	if _, err := trade(context.Background(), record, key); !errors.Is(err, errSignInUnrenewable) {
		t.Fatalf("the renewer's trade on a machine told of no sign-in client = %v, want errSignInUnrenewable", err)
	}
	if traded := broker.tradedSessions(); len(traded) != 2 {
		t.Fatalf("the broker was traded %d times; want no trade where nothing could renew the sign-in", len(traded))
	}
}

func TestARenewerTradesWithTheFilesItsCommandNamedRelatively(t *testing.T) {
	// Not parallel: it changes the working directory and environment of the whole process.
	const person = "ada@example.com"
	broker := newLoginBroker(t)
	issuer := loginIssuer(t, person)
	t.Setenv("AGENT_SECRETS_KEY_DIR", t.TempDir())
	t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
	t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
	t.Setenv(cipherclient.SessionVar, "")
	forceMetadataMachine(t)
	signInForTest(t, issuer)
	record, err := cipherclient.SignIns(os.Getenv).Choose("")
	if err != nil {
		t.Fatal(err)
	}
	key, err := record.Key()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := os.ReadFile(os.Getenv(cipherclient.SignInClientSecretFileVar))
	if err != nil {
		t.Fatal(err)
	}
	work := t.TempDir()
	if err := os.WriteFile(filepath.Join(work, "client-secret"), secret, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	t.Setenv(cipherclient.SignInClientSecretFileVar, "client-secret")
	for _, variable := range renewerEnv(os.Environ(), person, work) {
		name, value, _ := strings.Cut(variable, "=")
		t.Setenv(name, value)
	}
	t.Chdir("/")
	expires, err := tradeForRenewal(cipheraddr.New(broker.server.URL))(context.Background(), record, key)
	if err != nil || expires.IsZero() {
		t.Fatalf("the renewer's trade from / = %s, %v; want it to read the secret file its command named relative to %s", expires, err, work)
	}
}

func loginIssuer(t *testing.T, person string) *oidctest.Issuer {
	t.Helper()
	const deviceStem = "example-device-"
	const clientID, clientSecret = deviceStem + "client", deviceStem + "secret"
	issuer := oidctest.New(t)
	issuer.EnableDeviceFlow(issuer.PublishKey(t, "google-key"), clientID, clientSecret)
	issuer.SignInByDefault(map[string]any{"sub": person, "email": person, "email_verified": true})
	t.Setenv(cipherclient.SignInIssuerVar, issuer.URL())
	t.Setenv(cipherclient.SignInClientIDVar, clientID)
	t.Setenv(cipherclient.SignInClientSecretFileVar, writeLoginFile(t, "client-secret", clientSecret))
	return issuer
}

func signInForTest(t *testing.T, issuer *oidctest.Issuer) {
	t.Helper()
	ctx := testwait.Context(t)
	flow, err := cipherclient.SignInFlow(clientGetenv)
	if err != nil {
		t.Fatalf("read the sign-in client: %v", err)
	}
	if flow == nil || flow.Issuer != issuer.URL() {
		t.Fatal("the sign-in client must be configured for the test issuer")
	}
	authorization, err := flow.Start(ctx)
	if err != nil {
		t.Fatalf("start the device sign-in: %v", err)
	}
	if err := issuer.ApproveDeviceCode(authorization.UserCode); err != nil {
		t.Fatalf("approve the device sign-in: %v", err)
	}

	form := url.Values{
		"grant_type":    {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code":   {authorization.DeviceCode},
		"client_id":     {flow.ClientID},
		"client_secret": {flow.ClientSecret},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, issuer.URL()+"/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("make the device token request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := flow.HTTP.Do(req)
	if err != nil {
		t.Fatalf("redeem the approved device code: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("redeem the approved device code: HTTP %d, want 200", resp.StatusCode)
	}
	var token struct {
		IDToken      string `json:"id_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&token); err != nil {
		t.Fatalf("read the device token answer: %v", err)
	}
	if token.IDToken == "" || token.RefreshToken == "" {
		t.Fatal("the device token answer must carry both an ID token and a refresh token")
	}
	person, err := cipherclient.PersonOf(token.IDToken)
	if err != nil {
		t.Fatalf("read the person from the ID token: %v", err)
	}

	key, err := proof.NewKey()
	if err != nil {
		t.Fatalf("make the sign-in box key: %v", err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("read the sign-in box key's thumbprint: %v", err)
	}
	record := cipherclient.SignInRecord{
		Person: person, Issuer: flow.Issuer, ClientID: flow.ClientID,
		RefreshToken: token.RefreshToken, BoxKey: string(keyPEM(key)), Thumbprint: thumbprint,
		SignedInAt: time.Now().UTC(),
	}
	store := cipherclient.SignIns(os.Getenv)
	if err := store.Write(record); err != nil {
		t.Fatalf("store the test sign-in: %v", err)
	}
	record, err = store.Choose(record.Person)
	if err != nil {
		t.Fatalf("select the test sign-in: %v", err)
	}
	if _, err := registerSignInSession(ctx, brokerBaseURL(), store, record, key, false); err != nil {
		t.Fatalf("register the sign-in session: %v", err)
	}
}

func writeLoginFile(t *testing.T, name, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoginsSessionNameIsTheOneEveryLaterTradeAsks(t *testing.T) {
	t.Parallel()
	record := cipherclient.SignInRecord{Person: "ada@example.com", Thumbprint: "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"}
	if got, want := cipherclient.SessionFor(record), "signin-ada@example.com-abcdefghijkl"; got != want {
		t.Fatalf("SessionFor = %q, want %q", got, want)
	}
	if _, err := url.ParseQuery("session=" + url.QueryEscape(cipherclient.SessionFor(record))); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(fmt.Sprint(cipherclient.SessionFor(record)), " ") {
		t.Fatal("the session name carries a space, which no form field of a trade may")
	}
}

func TestASignInsFailedTradeNamesOnlyTheCureOfItsClass(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv).
	const held = "ada@example.com's credentials are held by Dispatch; they work again when ada@example.com signs in to Dispatch, or when Dispatch can confirm ada@example.com with Google again"
	for _, tc := range []struct {
		name   string
		status int
		body   map[string]any
		logins int
	}{
		{"a sign-in the broker revoked", http.StatusBadRequest, map[string]any{"error": "invalid_grant",
			"error_description": "The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client. ada@example.com's sign-in on this machine was revoked, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`."}, 1},
		{"a machine the deployment does not list", http.StatusBadRequest, map[string]any{"error": "invalid_request",
			"error_description": "The request is missing a required parameter, includes an invalid parameter value, includes a parameter more than once, or is otherwise malformed. The subject token was refused: exchange: no entry lists this identity: no entry lists the Google account box@fleet.iam.gserviceaccount.com, which the actor token names as the machine."}, 0},
		{"a person Dispatch holds", http.StatusBadRequest, map[string]any{"error": "membership_held", "error_description": held}, 0},
		{"a broker that answers 503", http.StatusServiceUnavailable, map[string]any{"error": "unavailable"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const person = "ada@example.com"
			broker := newLoginBroker(t)
			issuer := loginIssuer(t, person)
			keyDir := t.TempDir()
			t.Setenv("AGENT_SECRETS_KEY_DIR", keyDir)
			t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
			t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
			t.Setenv(cipherclient.SessionVar, "")
			forceMetadataMachine(t)
			t.Setenv("AGENT_SECRETS_HELPER_SOCK", filepath.Join(t.TempDir(), "absent.sock"))
			signInForTest(t, issuer)
			broker.lapse()
			broker.refuseTrades(tc.status, tc.body)

			_, signer, err := selectSigner(keyDir, io.Discard, true)
			if err == nil {
				_, _, err = newClient(cipheraddr.New(broker.server.URL)).Self(context.Background(), signer)
			}
			if err == nil {
				t.Fatal("a call whose trade the broker refused succeeded")
			}
			got := err.Error()
			if told := strings.Count(got, cipherclient.SignInCommand); told != tc.logins {
				t.Fatalf("the error reads %q; it names %s %d times, want %d", got, cipherclient.SignInCommand, told, tc.logins)
			}
			if strings.Contains(got, "run: ") {
				t.Fatalf("the error reads %q; want the broker's words and no hint added to them", got)
			}
			if tc.body["error_description"] != nil && !strings.Contains(got, tc.body["error_description"].(string)) {
				t.Errorf("the error reads %q; want the broker's own words %q", got, tc.body["error_description"])
			}
		})
	}
}

func TestLoginFindsTheMachineWithNoSetting(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it signals the test process or changes its signal handling (main.run, main.cmdLogin, signal.NotifyContext); it sets a package variable the package's other tests read (clientConfig set in cleanup).
	for _, row := range []struct {
		name     string
		audience string
		exit     int
	}{
		{"the broker names its audience", "agent-secrets-vm", 0},
		{"the broker names none", "", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker := newLoginBroker(t)
			broker.settings = storeSettings("gcp", row.audience)
			issuer := loginIssuer(t, "ada@example.com")
			metadata := gcptest.StartMetadataServer(t, "machine@example.iam.gserviceaccount.com")

			t.Setenv("HOME", t.TempDir())
			t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
			t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
			t.Setenv(cipherclient.SessionVar, "")
			t.Setenv(cipherclient.IdentityVar, "")
			t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", "")
			t.Cleanup(func() { clientConfig = nil })

			var stdout bytes.Buffer
			stderr := &approvingWriter{t: t, issuer: issuer}
			code := run([]string{"login"}, &stdout, stderr)
			if code != row.exit {
				t.Fatalf("login: exit %d, want %d (stderr %q)", code, row.exit, stderr.buf.String())
			}
			broker.mu.Lock()
			forms := slices.Clone(broker.forms)
			broker.mu.Unlock()
			if row.exit == 1 {
				if !strings.Contains(stderr.buf.String(), "names no exchange audience") || len(forms) != 0 {
					t.Fatalf("stderr %q, %d trades; want the refusal naming the broker's missing exchange audience, and no trade", stderr.buf.String(), len(forms))
				}
				if n := metadata.TotalRequests(); n != 0 {
					t.Fatalf("the metadata server saw %d requests; a broker naming no audience asks it nothing", n)
				}
				return
			}
			if len(forms) != 1 || forms[0].Get("actor_token") != "metadata-identity-token" || forms[0].Get("actor_token_type") != oauthwire.ActorTokenTypeMachine {
				t.Fatalf("the trades = %v; want one whose actor is the metadata server's identity token", forms)
			}
		})
	}
}

type loginPromptObserver func(string)

func (observe loginPromptObserver) Write(p []byte) (int, error) {
	observe(string(p))
	return len(p), nil
}

func TestLoginWithApproveFollowsTheStateTable(t *testing.T) {
	const (
		person         = "person@example.com"
		code           = "WXYZ-2345"
		expiresAt      = "2099-01-02T03:04:05Z"
		answerPage     = "https://broker.example/credentials/machine"
		configuredPage = "https://dispatch.example"
		revoked        = "The provided authorization grant (e.g., authorization code, resource owner credentials) or refresh token is invalid, expired, revoked, does not match the redirection URI used in the authorization request, or was issued to another client. person@example.com's sign-in on this machine was revoked, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`."
		sessions       = "Sessions started before this sign-in act under the sign-in they started with until they restart."
	)
	approved := loginTokenAnswer(map[string]any{
		"scope": "person approve", "approve_request": map[string]any{"state": "approved"},
	})
	state := func(name string) loginTrade {
		return loginTokenAnswer(map[string]any{"approve_request": map[string]any{"state": name}})
	}
	hang := loginTrade(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	for _, row := range []struct {
		name                         string
		polls                        []loginTrade
		exit                         int
		stdout, stderr               string
		page                         string
		approveOrigin, brokerCode    string
		noVerificationURI            bool
		wantDecisionDeadline         bool
		ordinary, older, googleFails bool
		earlierSignIns               [][]string
	}{
		{
			name: "opening", polls: []loginTrade{
				loginTokenAnswer(map[string]any{
					"scope": "person disapprove", "approve_request": map[string]any{"state": "pending"},
				}), approved,
			},
			page: configuredPage + "/credentials/machine", approveOrigin: configuredPage + "///", brokerCode: code + "\nsecond line",
		},
		{name: "without the flag", ordinary: true},
		{name: "confirmed", polls: []loginTrade{approved}, stdout: sessions, page: answerPage},
		{name: "confirmed after a broker outage", polls: []loginTrade{func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			writeLoginJSON(w, map[string]any{"error": "temporarily_unavailable"})
		}, approved}, stdout: sessions, page: answerPage},
		{name: "refused", polls: []loginTrade{state("refused")}, exit: 77, stderr: "refused", page: answerPage},
		{name: "the wait runs out", polls: []loginTrade{hang}, exit: 75, stderr: "the approve wait timed out.", page: answerPage, wantDecisionDeadline: true},
		{name: "expired", polls: []loginTrade{state("expired")}, exit: 75, stderr: "expired undecided", page: answerPage},
		{name: "revoked while waiting", polls: []loginTrade{func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			writeLoginJSON(w, map[string]any{"error": "invalid_grant", "error_description": revoked})
		}}, exit: 1, stderr: revoked, page: answerPage},
		{name: "interrupted", polls: []loginTrade{func(w http.ResponseWriter, r *http.Request) {
			self, err := os.FindProcess(os.Getpid())
			if err == nil {
				err = errors.Join(self.Signal(os.Interrupt), self.Release())
			}
			if err != nil {
				t.Errorf("interrupt login: %v", err)
			}
			hang(w, r)
		}}, exit: 75, stderr: "the approve wait was interrupted.", page: answerPage, wantDecisionDeadline: true},
		{name: "an older broker", older: true, exit: 1, stderr: "the broker opened no approve request. The sign-in holds person alone."},
		{name: "the page from the answer", polls: []loginTrade{approved}, page: answerPage},
		{name: "no page known", polls: []loginTrade{approved}, page: "Dispatch's machine-login page (/credentials/machine)", noVerificationURI: true},
		{name: "an earlier sign-in on this machine", polls: []loginTrade{approved}, page: answerPage, earlierSignIns: [][]string{{""}}},
		{name: "an earlier sign-in in a renamed file", polls: []loginTrade{approved}, page: answerPage, earlierSignIns: [][]string{{"record.json"}}},
		{name: "earlier sign-ins with a duplicate key", polls: []loginTrade{approved}, page: answerPage,
			earlierSignIns: [][]string{{"", "duplicate.json"}, {"other-prior.json"}}},
		{name: "Google never approves", googleFails: true, exit: 1, stderr: "expired_token"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv(cipherclient.SignInDirVar, filepath.Join(t.TempDir(), "signins"))
			t.Setenv("AGENT_SECRETS_HELPER_SOCK", filepath.Join(t.TempDir(), "absent.sock"))
			t.Setenv("AGENT_SECRETS_APPROVE_URL", row.approveOrigin)
			t.Cleanup(func() { clientConfig = nil })
			oldInterval, oldTimeout := approvePollInterval, signInTimeout
			approvePollInterval, signInTimeout = time.Millisecond, 4*time.Second
			t.Cleanup(func() { approvePollInterval, signInTimeout = oldInterval, oldTimeout })

			verificationURI := answerPage
			if row.noVerificationURI {
				verificationURI = ""
			}
			brokerCode := row.brokerCode
			if brokerCode == "" {
				brokerCode = code
			}
			var script []loginTrade
			switch {
			case row.googleFails:
			case row.ordinary, row.older:
				script = []loginTrade{loginTokenAnswer(nil)}
			default:
				script = append([]loginTrade{loginTokenAnswer(map[string]any{
					"approve_request": map[string]any{
						"state": "pending", "code": brokerCode, "expires_at": expiresAt, "verification_uri": verificationURI,
					},
				})}, row.polls...)
			}
			broker := newLoginBroker(t, script...)
			t.Setenv(cipherclient.BrokerURLVar, broker.server.URL)
			forceMetadataMachine(t)
			issuer := loginIssuer(t, person)

			store := cipherclient.SignIns(os.Getenv)
			var earlierKeys []string
			if len(row.earlierSignIns) > 0 {
				if err := os.MkdirAll(store.Dir, 0o700); err != nil {
					t.Fatal(err)
				}
			}
			for _, filenames := range row.earlierSignIns {
				key, err := proof.NewKey()
				if err != nil {
					t.Fatal(err)
				}
				earlierKey, err := proof.Thumbprint(&key.PublicKey)
				if err != nil {
					t.Fatal(err)
				}
				earlierKeys = append(earlierKeys, earlierKey)
				body, err := json.Marshal(cipherclient.SignInRecord{
					Person: person, RefreshToken: "not-a-secret-refresh-token", BoxKey: string(keyPEM(key)), Thumbprint: earlierKey,
				})
				if err != nil {
					t.Fatal(err)
				}
				for _, filename := range filenames {
					path := store.Path(person)
					if filename != "" {
						path = filepath.Join(store.Dir, filename)
					}
					if err := os.WriteFile(path, body, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}

			args := []string{"login", "--approve"}
			if row.ordinary {
				args = args[:1]
			}
			var stdout, stderr bytes.Buffer
			var sawRecordAtPrompt bool
			printedCode := brokerCode
			if strings.Contains(brokerCode, "\n") {
				printedCode = strconv.Quote(brokerCode)
			}
			observe := loginPromptObserver(func(text string) {
				if strings.Contains(text, printedCode) {
					record, err := store.Choose(person)
					sawRecordAtPrompt = err == nil && record.EnrollmentID == "enrollment-1" && !slices.Contains(earlierKeys, record.Thumbprint)
				}
			})
			var google io.Writer = &approvingWriter{t: t, issuer: issuer}
			if row.googleFails {
				google = loginPromptObserver(func(text string) {
					if userCodeLine.MatchString(text) {
						issuer.ExpireDeviceCodes()
					}
				})
			}
			if exit := run(args, &stdout, io.MultiWriter(&stderr, google, observe)); exit != row.exit {
				t.Fatalf("login exit = %d, want %d (stderr %q)", exit, row.exit, stderr.String())
			}

			broker.mu.Lock()
			forms := slices.Clone(broker.forms)
			broker.mu.Unlock()
			if len(forms) != len(script) {
				t.Fatalf("login made %d trades, want %d (stderr %q)", len(forms), len(script), stderr.String())
			}
			if row.stderr != "" && !strings.Contains(stderr.String(), row.stderr) {
				t.Errorf("stderr = %q, want %q", stderr.String(), row.stderr)
			}
			if row.googleFails {
				return
			}
			record, err := store.Choose(person)
			if err != nil || record.EnrollmentID != "enrollment-1" || len(record.Thumbprint) != 43 {
				t.Fatalf("login did not keep its sign-in and enrollment: %v", err)
			}
			for at, form := range forms {
				var want []string
				if at == 0 && !row.ordinary {
					want = []string{"true"}
				}
				if got := form[oauthwire.FormApprove]; !slices.Equal(got, want) {
					t.Errorf("trade %d sent approve=%q, want %q", at+1, got, want)
				}
				if form.Has("scope") || form.Get(oauthwire.FormSession) != cipherclient.SessionFor(record) {
					t.Errorf("trade %d: scope=%q, session=%q, want no scope and the recorded sign-in's session", at+1, form["scope"], form.Get(oauthwire.FormSession))
				}
			}
			if row.ordinary {
				if want := person + " is signed in on this machine (enrollment enrollment-1)\n"; stdout.String() != want {
					t.Errorf("stdout = %q, want %q", stdout.String(), want)
				}
				if text := stderr.String(); !userCodeLine.MatchString(text) || strings.Count(text, "\n") != 1 ||
					strings.Contains(text, code) || strings.Contains(text, "key ") {
					t.Errorf("stderr = %q, want only the Google sign-in prompt", text)
				}
				return
			}
			if row.older {
				if strings.Contains(stderr.String(), "key ") || strings.Contains(stderr.String(), code) {
					t.Errorf("stderr = %q, want no approval prompt without a request", stderr.String())
				}
				return
			}
			if !sawRecordAtPrompt {
				t.Error("the approve code printed before the new sign-in and enrollment were recorded")
			}
			text := stderr.String()
			for _, want := range []string{row.page, printedCode, "key " + record.Thumbprint[:12] + "…"} {
				if !strings.Contains(text, want) {
					t.Errorf("stderr = %q, want %q", text, want)
				}
			}
			if row.approveOrigin != "" && strings.Contains(text, answerPage) {
				t.Errorf("stderr = %q, want only the configured approval page", text)
			}
			if printedCode != brokerCode && strings.Contains(text, brokerCode) {
				t.Errorf("stderr = %q, want only the quoted code", text)
			}
			if row.exit == 0 {
				for _, want := range []string{"The sign-in holds approve.", row.stdout} {
					if !strings.Contains(stdout.String(), want) {
						t.Errorf("stdout = %q, want %q", stdout.String(), want)
					}
				}
			}
			if row.exit == 75 || row.exit == 77 {
				for _, want := range []string{"holds person alone", "stays live", "Dispatch's Settings", "agent-secrets login --approve", "new box key"} {
					if !strings.Contains(text, want) {
						t.Errorf("stderr = %q, want %q", text, want)
					}
				}
			}
			if row.wantDecisionDeadline && !strings.Contains(text, "until "+expiresAt) {
				t.Errorf("stderr = %q, want the decision deadline %s", text, expiresAt)
			}
			if len(earlierKeys) > 0 {
				notice, _, _ := strings.Cut(text, row.page)
				for _, want := range []string{"earlier sign-in", "stays live", "Dispatch's Settings"} {
					if strings.Count(notice, want) != len(earlierKeys) {
						t.Errorf("stderr before the approval page = %q, want %d occurrences of %q", notice, len(earlierKeys), want)
					}
				}
				for _, key := range earlierKeys {
					want := "key " + key[:12] + "…"
					if strings.Count(notice, want) != 1 {
						t.Errorf("stderr before the approval page = %q, want one notice for %q", notice, want)
					}
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestLoginWithApproveTakesNoArgument(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Cleanup(func() { clientConfig = nil })
	var stderr bytes.Buffer
	exit := run([]string{"login", "--approve", "x"}, io.Discard, &stderr)
	if exit != 2 || stderr.String() != "agent-secrets login: "+unexpectedArgument+"\n" {
		t.Fatalf("login --approve x = %d (stderr %q), want 2 and the positional argument refusal", exit, stderr.String())
	}
}

func TestTheSignInKeyPrintsInTheFixturesShortForm(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "short-thumbprint.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct{ Thumbprint, Shown string }
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 {
		t.Fatal("the short-thumbprint fixture has no cases")
	}
	for _, item := range fixture.Cases {
		t.Run(item.Thumbprint, func(t *testing.T) {
			if got := shortKey(item.Thumbprint); got != item.Shown {
				t.Errorf("shortKey(%q) = %q, want %q", item.Thumbprint, got, item.Shown)
			}
		})
	}
}
