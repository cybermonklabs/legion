package issuer

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/testtmp"
)

const (
	sessionsAccount      = "system:serviceaccount:envoy:sessions"
	registrarAccount     = "system:serviceaccount:envoy:identity"
	registrarAudience    = "envoy-broker"
	registrationAudience = "envoy-pod-registration"
	exchangeAudience     = "envoy-exchange"
	thumbprint           = "0Nz2_5VuNtyUrZ66FmQ_0vbkD8f0ZzT9xGS2HPfAWzc"
	otherThumbprint      = "9Nz2_5VuNtyUrZ66FmQ_0vbkD8f0ZzT9xGS2HPfAWzc"
)

type seenRegistration struct {
	method, path, authorization, contentType string
	body                                     map[string]any
}

type stubBroker struct {
	mu     sync.Mutex
	seen   []seenRegistration
	status int
	answer string
	*httptest.Server
}

func newStubBroker(t *testing.T) *stubBroker {
	t.Helper()
	b := &stubBroker{status: http.StatusOK}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		b.mu.Lock()
		b.seen = append(b.seen, seenRegistration{r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type"), body})
		status, answer := b.status, b.answer
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		if answer == "" {
			answer = `{"pod_uid": "x", "session": "x", "expires_at": "2026-12-25T00:00:00Z"}`
		}
		_, _ = io.WriteString(w, answer)
	}))
	t.Cleanup(b.Close)
	return b
}

func (b *stubBroker) registrations() []seenRegistration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]seenRegistration(nil), b.seen...)
}

func sessionArgs(socket, broker string) []string {
	return []string{
		"--socket", socket,
		"--broker", broker,
		"--registrar", registrarAccount,
		"--registrar-audience", registrarAudience,
		"--sessions", sessionsAccount,
		"--registration-audience", registrationAudience,
		"--exchange-audience", exchangeAudience,
	}
}

func ask(t *testing.T, socket string, req SessionRequest) (int, SessionAnswer, string) {
	t.Helper()
	raw, _ := json.Marshal(req)
	return askRaw(t, socket, string(raw))
}

func askRaw(t *testing.T, socket, raw string) (int, SessionAnswer, string) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}, Timeout: 20 * time.Second}
	res, err := client.Post("http://issuer/v1/session-token", "application/json", strings.NewReader(raw))
	if err != nil {
		t.Fatalf("ask the issuer's socket with %s: %v", raw, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	var answer SessionAnswer
	if res.StatusCode == http.StatusOK {
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatalf("the issuer's answer %q is no SessionAnswer: %v", body, err)
		}
	}
	return res.StatusCode, answer, string(body)
}

func registeredPod(t *testing.T, p *kubernetes.Provider, reg seenRegistration) string {
	t.Helper()
	podToken, _ := reg.body["pod_token"].(string)
	registered, err := p.PodVerifier([]string{registrationAudience}).Verify(context.Background(), podToken)
	if err != nil || registered.Subject != sessionsAccount {
		t.Fatalf("the registered pod token verified as %+v (%v), want a pod of %s at the registration audience", registered, err, sessionsAccount)
	}
	return registered.PodUID
}

func TestEachRequestRegistersTheSessionForThePodItKeepsForThatSessionAndKey(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	socket := testtmp.Socket(t, "issuer.sock")
	r := start(t, c, sessionArgs(socket, broker.URL)...)
	p := provider(t, r.url, c)
	ctx := context.Background()

	status, answer, body := ask(t, socket, SessionRequest{Session: "ses-alpha", Thumbprint: thumbprint})
	if status != http.StatusOK {
		t.Fatalf("the issuer answered %d %q, want 200 and the session's token", status, body)
	}
	seen := broker.registrations()
	if len(seen) != 1 {
		t.Fatalf("the broker saw %d registrations, want 1: %+v", len(seen), seen)
	}
	reg := seen[0]
	if reg.method != http.MethodPost || reg.path != "/v1/oauth/exchange/pod-sessions" || !strings.HasPrefix(reg.contentType, "application/json") {
		t.Fatalf("the registration was %s %s (%s), want POST /v1/oauth/exchange/pod-sessions with a JSON body", reg.method, reg.path, reg.contentType)
	}
	if len(reg.body) != 3 || reg.body["session"] != "ses-alpha" || reg.body["thumbprint"] != thumbprint {
		t.Fatalf("the registration's body is %v, want exactly pod_token, session ses-alpha and the session key's thumbprint", reg.body)
	}
	registrar, found := strings.CutPrefix(reg.authorization, "Bearer ")
	if !found {
		t.Fatalf("the registration's Authorization is %q, want a bearer", reg.authorization)
	}
	caller, err := p.CallerVerifier([]string{registrarAudience}).VerifyCaller(ctx, registrar)
	if err != nil || caller.Account.Address != registrarAccount || caller.Expiry.Sub(caller.IssuedAt) > time.Hour {
		t.Fatalf("the registrar token verified as %+v (%v), want the registrar %s for at most an hour", caller, err, registrarAccount)
	}
	podToken, _ := reg.body["pod_token"].(string)
	if pod := registeredPod(t, p, reg); pod != answer.PodUID || pod == "" {
		t.Fatalf("the registration names pod %q, want the answered pod %s", pod, answer.PodUID)
	}
	if _, err := p.PodVerifier([]string{exchangeAudience}).Verify(ctx, podToken); err == nil {
		t.Fatal("the registered pod token verifies at the exchange audience too, so the issuer's registration token could be traded")
	}
	traded, err := p.PodVerifier([]string{exchangeAudience}).Verify(ctx, answer.Token)
	if err != nil || traded.Subject != sessionsAccount || traded.PodUID != answer.PodUID {
		t.Fatalf("the session's token is %+v (%v), want the registered pod %s of %s at the exchange audience", traded, err, answer.PodUID, sessionsAccount)
	}
	if _, err := p.PodVerifier([]string{registrationAudience}).Verify(ctx, answer.Token); err == nil {
		t.Fatal("the session's token verifies at the registration audience too, so a session could register itself with it")
	}
	read, err := kubernetes.ReadPodToken(payload(t, answer.Token))
	if err != nil || read.PodName == "" || read.Expiry-read.IssuedAt != int64(time.Hour/time.Second) {
		t.Fatalf("ReadPodToken(the session's token) = %+v, %v; want its pod's name and a life of one hour", read, err)
	}
	if !strings.Contains(r.stderr.String(), fmt.Sprintf("uid %d", os.Getuid())) {
		t.Fatalf("the issuer logged no caller uid with the mint:\n%s", r.stderr)
	}

	status, again, body := ask(t, socket, SessionRequest{Session: "ses-alpha", Thumbprint: thumbprint})
	if status != http.StatusOK || again.PodUID != answer.PodUID {
		t.Fatalf("the same session and key asked again and were answered %d %q (pod %s), want the same pod %s", status, body, again.PodUID, answer.PodUID)
	}
	if seen := broker.registrations(); len(seen) != 2 || seen[1].body["session"] != "ses-alpha" || seen[1].body["thumbprint"] != thumbprint {
		t.Fatalf("the auth service saw %+v, want the same session and key registered again at the second request", seen)
	} else if pod := registeredPod(t, p, seen[1]); pod != answer.PodUID {
		t.Fatalf("the second request registered pod %s, want the same pod %s", pod, answer.PodUID)
	}

	pods := map[string]string{"ses-alpha " + thumbprint: answer.PodUID}
	for _, other := range []SessionRequest{
		{Session: "ses-alpha", Thumbprint: otherThumbprint},
		{Session: "ses-beta", Thumbprint: thumbprint},
	} {
		status, answered, body := ask(t, socket, other)
		seen := broker.registrations()
		last := seen[len(seen)-1]
		if status != http.StatusOK || last.body["session"] != other.Session || last.body["thumbprint"] != other.Thumbprint || registeredPod(t, p, last) != answered.PodUID {
			t.Fatalf("%+v was answered %d %q and registered %+v, want its own pod registered for that session and key", other, status, body, last)
		}
		for pair, pod := range pods {
			if pod == answered.PodUID {
				t.Fatalf("%+v got the pod %s of %s, want a new pod for a session and key not seen before", other, pod, pair)
			}
		}
		pods[other.Session+" "+other.Thumbprint] = answered.PodUID
	}
}

func TestASessionsTokenLivesTheIssuersLifetime(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	socket := testtmp.Socket(t, "issuer.sock")
	start(t, c, append([]string{"--lifetime", "5m"}, sessionArgs(socket, broker.URL)...)...)

	status, answer, body := ask(t, socket, SessionRequest{Session: "ses-alpha", Thumbprint: thumbprint})
	if status != http.StatusOK {
		t.Fatalf("the issuer answered %d %q, want 200", status, body)
	}
	read, err := kubernetes.ReadPodToken(payload(t, answer.Token))
	if err != nil || read.Expiry-read.IssuedAt != int64((5*time.Minute)/time.Second) || answer.ExpiresAt.Unix() != read.Expiry {
		t.Fatalf("the session's token is %+v (%v), answered as expiring at %v, want a life of the issuer's 5m", read, err, answer.ExpiresAt)
	}
}

func TestTheBrokersRefusalOfARegistrationGivesTheSessionNoToken(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	broker.status = http.StatusConflict
	broker.answer = `{"error": "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR", "message": "held"}`
	socket := testtmp.Socket(t, "issuer.sock")
	start(t, c, sessionArgs(socket, broker.URL)...)

	status, answer, body := ask(t, socket, SessionRequest{Session: "ses-alpha", Thumbprint: thumbprint})
	if status != http.StatusConflict || answer.Token != "" || !strings.Contains(body, "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR") {
		t.Fatalf("the issuer answered %d %q, want the broker's 409 and why, and no token", status, body)
	}
	for _, malformed := range []string{
		`{"thumbprint": "` + thumbprint + `"}`,
		`{"session": "ses-alpha"}`,
		`{"session": "ses-alpha", "thumbprint": "short"}`,
		`{"session": "ses-alpha", "thumbprint": "` + thumbprint + `", "pod_uid": "6a4c34b6-58f2-4ba5-a1b1-7f4ab1e2c001"}`,
	} {
		if status, _, _ := askRaw(t, socket, malformed); status != http.StatusBadRequest {
			t.Errorf("the request %s answered %d, want 400", malformed, status)
		}
	}
	if n := len(broker.registrations()); n != 1 {
		t.Fatalf("the broker saw %d registrations, want the one refused: a malformed request registers nothing", n)
	}
}

func TestTheSocketIsReplacedAtStartAndClosedToOtherUsers(t *testing.T) {
	c := clocktest.New(time.Now())
	broker := newStubBroker(t)
	socket := testtmp.Socket(t, "issuer.sock")
	stale, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	stale.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = stale.Close()

	start(t, c, sessionArgs(socket, broker.URL)...)
	info, err := os.Stat(socket)
	if err != nil || info.Mode()&os.ModeSocket == 0 || info.Mode().Perm() != 0o660 {
		t.Fatalf("the socket is %v (%v), want a socket of mode 0660, open to no other user", info.Mode(), err)
	}
	if status, _, body := ask(t, socket, SessionRequest{Session: "ses-alpha", Thumbprint: thumbprint}); status != http.StatusOK {
		t.Fatalf("the issuer did not answer on the socket it replaced: %d %s", status, body)
	}

	occupied := testtmp.Socket(t, "issuer.sock")
	if err := os.WriteFile(occupied, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, stderr := refused(t, c, sessionArgs(occupied, broker.URL)...); code != 1 {
		t.Fatalf("the issuer over a file that is not a socket exited %d, want 1:\n%s", code, stderr)
	}
	if raw, err := os.ReadFile(occupied); err != nil || string(raw) != "not a socket" {
		t.Fatalf("the issuer removed or changed a file that is not its socket: %q, %v", raw, err)
	}
}
