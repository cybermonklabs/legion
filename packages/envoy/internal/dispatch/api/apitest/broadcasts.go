//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type BroadcastListener struct {
	sync.Mutex
	Sends []struct{ Target, key, Body string }
}

func NewBroadcastListener(
	t *testing.T, sessionsJSON string, intercepts ...func(http.ResponseWriter, *http.Request) bool,
) (*httptest.Server, *BroadcastListener) {
	t.Helper()
	return NewBroadcastListenerOn(t, sessionsJSON, time.Now, intercepts...)
}

func NewBroadcastListenerOn(
	t *testing.T, sessionsJSON string, now func() time.Time, intercepts ...func(http.ResponseWriter, *http.Request) bool,
) (*httptest.Server, *BroadcastListener) {
	t.Helper()
	state := &BroadcastListener{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, intercept := range intercepts {
			if intercept(w, r) {
				return
			}
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			WriteSessionRecordAt(t, w, sessionsJSON, strings.TrimPrefix(r.URL.Path, "/v1/registry/"), now())
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessionsJSON))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request struct {
				TargetSession  string `json:"target_session"`
				IdempotencyKey string `json:"idempotency_key"`
				Message        string `json:"message"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode broadcast send: %v", err)
			}
			state.Lock()
			state.Sends = append(state.Sends, struct{ Target, key, Body string }{
				request.TargetSession, request.IdempotencyKey, request.Message,
			})
			state.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"envelope-` + request.TargetSession + `","recipient":"` + request.TargetSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, server.Close)
	return server, state
}

func (l *BroadcastListener) Targets() []string {
	l.Lock()
	defer l.Unlock()
	targets := make([]string, 0, len(l.Sends))
	for _, send := range l.Sends {
		targets = append(targets, send.Target)
	}
	sort.Strings(targets)
	return targets
}

func PostBroadcast(t *testing.T, handler http.Handler, input map[string]any, login string) *httptest.ResponseRecorder {
	t.Helper()
	return PostBroadcastKeyed(t, handler, input, login, uuid.NewString())
}

func PostBroadcastKeyed(t *testing.T, handler http.Handler, input map[string]any, login, key string) *httptest.ResponseRecorder {
	t.Helper()
	return KeyedRequest(t, handler, http.MethodPost, "/api/v1/broadcasts", input, login, key)
}

type BroadcastResponse struct {
	ID         string `json:"id"`
	Body       string `json:"body"`
	Delivery   string `json:"delivery"`
	Recipients []struct {
		SessionID string          `json:"session_id"`
		Message   model.Message   `json:"message"`
		Replies   []model.Message `json:"replies"`
	} `json:"recipients"`
	Excluded []struct {
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
		Reason    string `json:"reason"`
	} `json:"excluded"`
}

const BroadcastSessions = `[
	{"session_id":"planner","title":"Planner","capabilities":["btw","steer"],"last_seen":300},
	{"session_id":"tester","title":"Tester","capabilities":["btw","steer"],"last_seen":200},
	{"session_id":"reviewer","title":"Reviewer","capabilities":["aside"],"last_seen":100}
]`

func SendTargets(response BroadcastResponse) []string {
	targets := make([]string, 0, len(response.Recipients))
	for _, recipient := range response.Recipients {
		targets = append(targets, recipient.SessionID)
	}
	sort.Strings(targets)
	return targets
}

func EqualStrings(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range got {
		if got[index] != want[index] {
			return false
		}
	}
	return true
}
