package wake

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/listenerconn/listenerconntest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type accountTokens struct {
	tokens []string
	err    error
	reads  int
}

func (a *accountTokens) Read() (string, error) {
	if a.err != nil {
		return "", a.err
	}
	token := a.tokens[min(a.reads, len(a.tokens)-1)]
	a.reads++
	return token, nil
}

func (*accountTokens) Forget() {}

func staticAccount(token string) *accountTokens { return &accountTokens{tokens: []string{token}} }

func listenerClient(t *testing.T) *http.Client {
	t.Helper()
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}

type listenerSend struct {
	listenerwire.SendRequest
	method, path, bearer, reads string
}

type listenerStandIn struct {
	server   *httptest.Server
	mu       sync.Mutex
	sends    []listenerSend
	statuses []int
	bodies   []string
}

func startListener(t *testing.T, statuses ...int) *listenerStandIn {
	t.Helper()
	l := &listenerStandIn{statuses: statuses}
	l.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		send := listenerSend{method: r.Method, path: r.URL.Path, bearer: r.Header.Get("Authorization"), reads: r.Header.Get(listenerwire.ReadsHeader)}
		if err := json.NewDecoder(r.Body).Decode(&send.SendRequest); err != nil {
			t.Errorf("decode a send: %v", err)
		}
		l.mu.Lock()
		defer l.mu.Unlock()
		l.sends = append(l.sends, send)
		status := http.StatusOK
		if len(l.statuses) > 0 {
			status, l.statuses = l.statuses[0], l.statuses[1:]
		}
		body := `{"event_id":"stored-` + send.IdempotencyKey + `"}`
		if len(l.bodies) > 0 {
			body, l.bodies = l.bodies[0], l.bodies[1:]
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(l.server.Close)
	return l
}

func (l *listenerStandIn) envoy() *Envoy {
	return &Envoy{URL: l.server.URL, Account: staticAccount("account-token"), HTTP: l.server.Client()}
}

func (l *listenerStandIn) sent() []listenerSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	sent := l.sends
	l.sends = nil
	return sent
}

// With no lane named, a wake goes to the listener's send route as the broker's own account, whose
// token is read for each call, and the broker writes one line with the event the listener stored and
// the session.
func TestAWakeWithNoLaneGoesThroughTheListener(t *testing.T) {
	t.Parallel()
	listener, now := startListener(t), time.Now()
	capture := &logtest.Recorder{}
	envoy := listener.envoy()
	envoy.Account = &accountTokens{tokens: []string{"account-token-1", "account-token-2"}}
	w := &Wakes{Pool: storetest.Open(t).Pool, Listener: envoy, Log: slog.New(capture)}
	for _, bearer := range []string{"Bearer account-token-1", "Bearer account-token-2"} {
		record(t, w, "sess-123", requestID, "expired", now)
		before := len(linesAt(capture, slog.LevelInfo))
		sendOwed(t, w, now)
		sent := listener.sent()
		if len(sent) != 1 {
			t.Fatalf("the listener was sent %d wakes; want one", len(sent))
		}
		got := sent[0]
		if got.method != http.MethodPost || got.path != "/v1/messages/send" || got.bearer != bearer {
			t.Fatalf("the broker sent %s %s with %q; want POST /v1/messages/send with %q", got.method, got.path, got.bearer, bearer)
		}
		if got.TargetSession != "sess-123" || got.Source != "envoy" || got.Message != "secret request expired" || got.Payload == nil {
			t.Fatalf("the broker sent %+v; want session sess-123 told by envoy that its secret request expired", got.SendRequest)
		}
		var payload secretRequestPayload
		if err := json.Unmarshal([]byte(*got.Payload), &payload); err != nil || payload != (secretRequestPayload{"secret-request", requestID, "expired"}) {
			t.Fatalf("the wake's payload is %s, %v", *got.Payload, err)
		}
		lines := linesAt(capture, slog.LevelInfo)[before:]
		if len(lines) != 1 || lines[0]["event_id"] != "stored-"+got.IdempotencyKey || lines[0]["session"] != "sess-123" {
			t.Fatalf("the broker logged %v; want one line with the stored event and its session", lines)
		}
	}
	if left := owedIn(t, w.Pool); len(left) != 0 {
		t.Fatalf("the broker still owes %+v", left)
	}
}

// The repeat after a refused token presents the token that its file holds by then, however soon it
// follows.
func TestARepeatAfterARefusedTokenReadsTheTokenAgain(t *testing.T) {
	t.Parallel()
	listener, now := startListener(t, http.StatusUnauthorized), time.Now()
	file := filepath.Join(t.TempDir(), "account-token")
	w := &Wakes{Pool: storetest.Open(t).Pool, Listener: NewEnvoy(listener.server.URL, "EXAMPLE_TOKEN_FILE", file), Log: slog.New(slog.DiscardHandler)}
	record(t, w, "sess-123", requestID, "expired", now)
	write := func(token string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(token+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("token-1")
	if err := w.SendOwed(t.Context(), now); err == nil {
		t.Fatal("a refused token was reported as a sent wake")
	}
	write("token-2")
	sendOwed(t, w, now.Add(shortestPause))
	sent := listener.sent()
	if len(sent) != 2 || sent[0].bearer != "Bearer token-1" || sent[1].bearer != "Bearer token-2" {
		t.Fatalf("the broker sent %+v; want the wake under token-1 and again under token-2", sent)
	}
}

// A listener that failed, was busy, did not admit the broker's token or named no event it stored is
// sent the wake again under the same key. One that refused the wake itself is not: the wake ends with
// a warning that names it.
func TestTheListenersAnswerSaysWhetherAWakeIsSentAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		status int
		body   string
		again  bool
	}{
		{http.StatusInternalServerError, "", true},
		{http.StatusServiceUnavailable, "", true},
		{http.StatusTooManyRequests, "", true},
		{http.StatusRequestTimeout, "", true},
		{http.StatusUnauthorized, "", true},
		{http.StatusForbidden, "", true},
		{http.StatusOK, "{}", true},
		{http.StatusBadRequest, "", false},
		{http.StatusNotFound, "", false},
	} {
		t.Run(http.StatusText(row.status)+row.body, func(t *testing.T) {
			t.Parallel()
			listener, now := startListener(t, row.status), time.Now()
			listener.bodies = []string{row.body}
			capture := &logtest.Recorder{}
			w := &Wakes{Pool: storetest.Open(t).Pool, Listener: listener.envoy(), Log: slog.New(capture)}
			record(t, w, "sess-123", requestID, "expired", now)
			if err := w.SendOwed(t.Context(), now); (err != nil) != row.again {
				t.Fatalf("SendOwed = %v; want an error only for a wake it sends again (%t)", err, row.again)
			}
			first := listener.sent()
			sendOwed(t, w, now.Add(shortestPause))
			repeats := listener.sent()
			if left := owedIn(t, w.Pool); len(first) != 1 || len(left) != 0 {
				t.Fatalf("the broker sent %d wakes and still owes %+v; want one sent and none owed", len(first), left)
			}
			warnings := linesAt(capture, slog.LevelWarn)
			if !row.again {
				if len(repeats) != 0 || len(warnings) != 1 || warnings[0]["session"] != "sess-123" || warnings[0]["request"] != requestID {
					t.Fatalf("a refused wake was sent %d more times with the warnings %v; want none and one warning naming it", len(repeats), warnings)
				}
				return
			}
			if len(repeats) != 1 || repeats[0].IdempotencyKey != first[0].IdempotencyKey || len(warnings) != 0 {
				t.Fatalf("a wake whose send failed was sent again as %+v with the warnings %v; want once more under the key %q", repeats, warnings, first[0].IdempotencyKey)
			}
		})
	}
}

func TestAFailedSendPrintsNoCredentialOfTheListenersURL(t *testing.T) {
	t.Parallel()
	const password, user = "madeUpWakePassword0123", "madeUpWakeUser0123"
	now := time.Now()
	w := &Wakes{Pool: storetest.Open(t).Pool, Listener: &Envoy{URL: "http://" + user + ":" + password + "@" + testport.Refused(t), Account: staticAccount("tok"), HTTP: listenerClient(t)}}
	record(t, w, "sess-123", requestID, "expired", now)
	err := w.SendOwed(t.Context(), now)
	if err == nil {
		t.Fatal("a send that no listener took reported no failure")
	}
	for _, secret := range []string{user, password} {
		if strings.Contains(err.Error(), secret[:10]) {
			t.Fatalf("the failure %q holds %q", err, secret[:10])
		}
	}
}

func TestNoWakeGoesOutWithoutTheAccountToken(t *testing.T) {
	t.Parallel()
	listener, now := startListener(t), time.Now()
	envoy := listener.envoy()
	envoy.Account = &accountTokens{err: errors.New("the token file is missing")}
	w := &Wakes{Pool: storetest.Open(t).Pool, Listener: envoy}
	record(t, w, "sess-123", requestID, "expired", now)
	if err := w.SendOwed(t.Context(), now); err == nil || !strings.Contains(err.Error(), "the token file is missing") {
		t.Fatalf("SendOwed = %v; want the unread account token named", err)
	}
	if sent := listener.sent(); len(sent) != 0 {
		t.Fatalf("a notice went out with no account token: %+v", sent)
	}
}

func TestABrokerThatNamesNeitherPathOwesNoWake(t *testing.T) {
	t.Parallel()
	w := &Wakes{Pool: storetest.Open(t).Pool}
	record(t, w, "sess-123", requestID, "expired", time.Now())
	if owed := owedIn(t, w.Pool); len(owed) != 0 {
		t.Fatalf("a broker with no lane and no listener recorded %+v", owed)
	}
}

func TestTheWakeClientClosesAnUnusedConnectionBeforeTheListenerDoes(t *testing.T) {
	listenerconntest.RequireUnusedConnectionClosed(t, func(baseURL string) (*http.Client, func(context.Context) error) {
		client := newHTTPClient()
		return client, func(ctx context.Context) error {
			_, _ = (&Envoy{URL: baseURL, Account: staticAccount("token"), HTTP: client}).send(ctx, owedWake{SessionID: "ses_waiting", RequestID: "request", State: "approved"})
			return nil
		}
	})
}
