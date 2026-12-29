package wake

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerconn/listenerconntest"
	"github.com/sjawhar/envoy/listenerwire"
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

func staticAccount(token string) *accountTokens { return &accountTokens{tokens: []string{token}} }

type capturingHandler struct {
	records *[]slog.Record
}

func (h capturingHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h capturingHandler) Handle(_ context.Context, r slog.Record) error {
	*h.records = append(*h.records, r)
	return nil
}

func (h capturingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h capturingHandler) WithGroup(string) slog.Handler { return h }

func TestNotifyPresentsTheAccountToken(t *testing.T) {
	var gotMethod, gotPath, gotAuth string
	var gotBody listenerwire.SendRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Fatalf("decode body: %v", err)
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()

	account := &accountTokens{tokens: []string{"account-token-1", "account-token-2"}}
	e := Envoy{URL: srv.URL, Account: account, HTTP: srv.Client()}
	e.Notify(context.Background(), "sess-123", "req-456", "approved")
	if gotAuth != "Bearer account-token-1" {
		t.Fatalf("authorization: got %q, want the account's token", gotAuth)
	}
	e.Notify(context.Background(), "sess-123", "req-456", "approved")
	if gotAuth != "Bearer account-token-2" {
		t.Fatalf("authorization: got %q, want the account's rotated token", gotAuth)
	}

	if gotMethod != http.MethodPost {
		t.Fatalf("method: got %q, want POST", gotMethod)
	}
	if gotPath != "/v1/messages/send" {
		t.Fatalf("path: got %q, want /v1/messages/send", gotPath)
	}
	if gotBody.TargetSession != "sess-123" {
		t.Fatalf("target_session: got %q, want %q", gotBody.TargetSession, "sess-123")
	}
	if gotBody.Source != "envoy" {
		t.Fatalf("source: got %q, want %q (contracts.Envelope.Validate's enum has no agent-secrets entry)", gotBody.Source, "envoy")
	}
	if gotBody.Message != "secret request approved" {
		t.Fatalf("message: got %q, want %q", gotBody.Message, "secret request approved")
	}

	if gotBody.Payload == nil {
		t.Fatal("the send carried no payload")
	}
	var payload secretRequestPayload
	if err := json.Unmarshal([]byte(*gotBody.Payload), &payload); err != nil {
		t.Fatalf("payload is not JSON-encoded text: %v", err)
	}
	if payload.Type != "secret-request" {
		t.Fatalf("payload.type: got %q, want %q", payload.Type, "secret-request")
	}
	if payload.RequestID != "req-456" {
		t.Fatalf("payload.request_id: got %q, want %q", payload.RequestID, "req-456")
	}
	if payload.State != "approved" {
		t.Fatalf("payload.state: got %q, want %q", payload.State, "approved")
	}
}

type noticeListener struct {
	answers []int
	taken   []string
	keys    []string
	stored  int
}

const answerLost = 0

func (l *noticeListener) RoundTrip(r *http.Request) (*http.Response, error) {
	status := l.answers[len(l.keys)]
	var sent listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
		return nil, err
	}
	key := sent.IdempotencyKey
	l.keys = append(l.keys, key)
	if (status == answerLost || status == http.StatusOK) && (key == "" || !slices.Contains(l.taken, key)) {
		l.taken = append(l.taken, key)
		l.stored++
	}
	if status == answerLost {
		return nil, errors.New("the connection was lost before its answer")
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: http.NoBody, Request: r}, nil
}

func TestNotifySendsTheSameNoticeAgainUntilAnAnswerIsFinal(t *testing.T) {
	const unavailable = http.StatusServiceUnavailable
	for _, row := range []struct {
		name    string
		taken   []string
		answers []int
		within  time.Duration
		tries   int
		stored  int
		warned  bool
	}{
		{name: "the first answer is lost", answers: []int{answerLost, http.StatusOK}, tries: 2, stored: 1},
		{name: "two tries are answered 503", answers: []int{unavailable, unavailable, http.StatusOK}, tries: 3, stored: 1},
		{name: "every try is answered 500", answers: []int{500, 500, 500, 500}, tries: 3, warned: true},
		{name: "every answer is lost", answers: []int{answerLost, answerLost, answerLost, answerLost}, tries: 3, stored: 1, warned: true},
		{name: "the listener refuses the notice", answers: []int{http.StatusNotFound, http.StatusOK}, tries: 1, warned: true},
		{name: "the caller's context ends before the second try", answers: []int{unavailable, http.StatusOK}, within: time.Millisecond, tries: 1, warned: true},
		{name: "another sender used the request and its state as a key first", taken: []string{"secret-request:req-456:expired"}, answers: []int{http.StatusOK}, tries: 1, stored: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				var records []slog.Record
				logtest.SetDefault(t, capturingHandler{records: &records})
				ctx := context.Background()
				if row.within > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, row.within)
					defer cancel()
				}
				listener := &noticeListener{taken: row.taken, answers: row.answers}
				e := Envoy{URL: "http://listener.invalid", Account: staticAccount("tok"), HTTP: &http.Client{Transport: listener}}
				e.Notify(ctx, "sess-123", "req-456", "expired")
				if len(listener.keys) != row.tries {
					t.Errorf("the notice was sent %d times, want %d", len(listener.keys), row.tries)
				}
				if keys := slices.Compact(slices.Clone(listener.keys)); len(keys) != 1 {
					t.Errorf("the tries of one notice carried the keys %q, want one key", keys)
				}
				if listener.stored != row.stored {
					t.Errorf("the listener stored %d copies of the notice sent under %q, want %d", listener.stored, listener.keys, row.stored)
				}
				warnings := 0
				for _, record := range records {
					if record.Level == slog.LevelWarn {
						warnings++
					}
				}
				want := 0
				if row.warned {
					want = 1
				}
				if warnings != want {
					t.Errorf("Notify logged %d warnings, want %d: only the last failure of a notice that never got through", warnings, want)
				}
			})
		})
	}
}

func TestTwoNoticesOfOneRequestAndStateCarryDifferentKeys(t *testing.T) {
	listener := &noticeListener{answers: []int{http.StatusOK, http.StatusOK}}
	e := Envoy{URL: "http://listener.invalid", Account: staticAccount("tok"), HTTP: &http.Client{Transport: listener}}
	for range 2 {
		e.Notify(context.Background(), "sess-123", "req-456", "expired")
	}
	if len(listener.keys) != 2 || listener.keys[0] == listener.keys[1] {
		t.Fatalf("two notices were sent under the keys %q, want two that differ: a key that repeats can be known before its notice goes out", listener.keys)
	}
}

func TestNotifyLogsNoCredentialOfTheEnvoyURL(t *testing.T) {
	var records []slog.Record
	logtest.SetDefault(t, capturingHandler{records: &records})
	const password, user = "madeUpWakePassword0123", "madeUpWakeUser0123"
	e := Envoy{URL: "http://" + user + ":" + password + "@" + testport.Refused(t), Account: staticAccount("tok"), HTTP: &http.Client{Transport: &http.Transport{}}}
	testwait.Bubble(t, func(testing.TB) { e.Notify(context.Background(), "sess-123", "req-456", "approved") })
	if len(records) == 0 {
		t.Fatal("expected a warning to be logged for the connection failure, got none")
	}
	var logged strings.Builder
	for _, record := range records {
		logged.WriteString(record.Message)
		record.Attrs(func(a slog.Attr) bool { logged.WriteString(" " + a.Key + "=" + a.Value.String()); return true })
	}
	for _, secret := range []string{user, password} {
		if strings.Contains(logged.String(), secret[:10]) {
			t.Fatalf("the warning %q holds %q", logged.String(), secret[:10])
		}
	}
}

func TestNotifySendsNothingWithoutTheAccountToken(t *testing.T) {
	sent := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = true
		w.WriteHeader(200)
	}))
	defer srv.Close()
	var records []slog.Record
	logtest.SetDefault(t, capturingHandler{records: &records})

	e := Envoy{URL: srv.URL, Account: &accountTokens{err: errors.New("the token file is missing")}, HTTP: srv.Client()}
	e.Notify(context.Background(), "sess-123", "req-456", "approved")
	if sent {
		t.Fatal("a notice went out with no account token")
	}
	if len(records) == 0 {
		t.Fatal("expected a warning naming the unread account token, got none")
	}
}

func TestTheWakeClientClosesAnUnusedConnectionBeforeTheListenerDoes(t *testing.T) {
	listenerconntest.RequireUnusedConnectionClosed(t, func(baseURL string) (*http.Client, func(context.Context) error) {
		client := NewHTTPClient()
		return client, func(ctx context.Context) error {
			Envoy{URL: baseURL, Account: staticAccount("token"), HTTP: client}.Notify(ctx, "ses_waiting", "request", "approved")
			return nil
		}
	})
}
