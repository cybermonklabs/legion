//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	StoppedAgent  = "stopped-1"
	StoppedNewest = "stopped-2"
	HandedOffRole = "legion-test-test-1-planner"
	UnstartedRole = "legion-test-test-1-reviewer"
)

// hand-off subject it publishes it on (listenerwire.LegionHandoffSubject). While refuseSends is set
type stoppedAgentListener struct {
	*httptest.Server
	RefuseSends        atomic.Bool
	StoreSends         atomic.Bool
	NotAnswering       atomic.Bool
	WritesFalse        atomic.Bool
	RolesDown          atomic.Bool
	HolderUnresponsive atomic.Bool
	PublishAnswer      atomic.Int32
	RoleHolder         atomic.Pointer[string]

	mu        sync.Mutex
	sends     []string
	publishes []map[string]any
	handoffs  []string
}

func NewStoppedAgentListener(t *testing.T) *stoppedAgentListener {
	t.Helper()
	listener := &stoppedAgentListener{}
	listener.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/legion/"):
			t.Errorf("Dispatch asked the listener %s %s: it reads none of the listener's Legion routes", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
			refusal := map[string]any{"error": contracts.NoLiveSession + " " + id, "state": "gone"}
			if id == StoppedAgent || id == StoppedNewest {
				listener.says(refusal, "handoff")
			}
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(refusal)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/") && listener.RolesDown.Load():
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":"service starting"}`))
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
			if holder := listener.RoleHolder.Load(); holder != nil {
				state := "live"
				if listener.HolderUnresponsive.Load() {
					state = "unresponsive"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"role": role, "holder": *holder, "holder_state": state, "title": "planner " + *holder,
					"capabilities": []string{"aside", "btw", "steer"},
				})
				return
			}
			refusal := map[string]any{"error": "no holder for role " + role, "reason": "unclaimed"}
			listener.says(refusal, "answering")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(refusal)
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/send/routine-v1"):
			if r.URL.Path == "/v1/messages/send/routine-v1" {
				w.Header().Set("Envoy-Routine-Delivery", "1")
			}
			var input struct {
				TargetSession string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listener.mu.Lock()
			defer listener.mu.Unlock()
			listener.sends = append(listener.sends, input.TargetSession)
			count := len(listener.sends)
			if listener.RefuseSends.Load() {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no live session ` + input.TargetSession + `"}`))
				return
			}
			if listener.StoreSends.Load() {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"event_id": "stored-" + strconv.Itoa(count), "recipient": input.TargetSession,
					"recipient_state": "gone", "state": "stopped",
				})
				return
			}
			listener.handoffs = append(listener.handoffs, listenerwire.LegionHandoffSubject("test", input.TargetSession))
			_ = json.NewEncoder(w).Encode(map[string]any{
				"event_id": "handed-off-" + strconv.Itoa(count), "recipient": input.TargetSession,
			})
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/publish" || r.URL.Path == "/v1/messages/publish/routine-v1"):
			if r.URL.Path == "/v1/messages/publish/routine-v1" {
				w.Header().Set("Envoy-Routine-Delivery", "1")
			}
			var input map[string]any
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode listener publish: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			listener.mu.Lock()
			defer listener.mu.Unlock()
			listener.publishes = append(listener.publishes, input)
			count := len(listener.publishes)
			topic, _ := input["topic"].(string)
			name, isRole := strings.CutPrefix(topic, contracts.RoleTopicPrefix)
			claim, err := contracts.RoleClaimOf(name)
			if !isRole || err != nil {
				t.Errorf("read the role of the publish on %q: %v", topic, err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch {
			case listener.PublishAnswer.Load() == http.StatusOK:
				_ = json.NewEncoder(w).Encode(map[string]any{
					"event_id": "delivered-" + strconv.Itoa(count), "topic": topic, "holder": "woken", "holder_state": "live",
				})
			case listener.PublishAnswer.Load() == http.StatusNotFound:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"no holder for role ` + claim.Key +
					`","reason":"unclaimed","claim_revision":0}`))
			case claim.Key == HandedOffRole && !listener.NotAnswering.Load():
				listener.handoffs = append(listener.handoffs, listenerwire.LegionHandoffSubject("test", StoppedNewest))
				_ = json.NewEncoder(w).Encode(map[string]any{
					"event_id": "handed-off-" + strconv.Itoa(count), "topic": topic, "recipient": StoppedNewest,
				})
			default:
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"event_id": "kept-" + strconv.Itoa(count), "topic": topic, "kept": true,
					"kept_reason": "unclaimed", "kept_until": 1793003600000,
				})
			}
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

func (l *stoppedAgentListener) says(refusal map[string]any, field string) {
	switch {
	case !l.NotAnswering.Load():
		refusal[field] = true
	case l.WritesFalse.Load():
		refusal[field] = false
	}
}

func (l *stoppedAgentListener) Sent() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.sends...)
}

func (l *stoppedAgentListener) Published() []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]map[string]any{}, l.publishes...)
}

func (l *stoppedAgentListener) HandedOff() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string{}, l.handoffs...)
}

func RequireHandedOffTo(t *testing.T, listener *stoppedAgentListener, sessionID string, count int) {
	t.Helper()
	subject := listenerwire.LegionHandoffSubject("test", sessionID)
	if got := listener.HandedOff(); len(got) != count || slices.ContainsFunc(got, func(handed string) bool { return handed != subject }) {
		t.Fatalf("the listener handed off %v, want %d hand-offs on %s", got, count, subject)
	}
}

func AssertHandedOff(t *testing.T, name string, message model.Message, sessionID string) {
	t.Helper()
	if got := message.Deliveries; len(got) != 1 || got[0].Attempt != 1 || got[0].State != "sent" ||
		got[0].SessionID != sessionID || got[0].Error != nil {
		t.Fatalf("%s: deliveries = %#v, want attempt 1 sent to %s", name, got, sessionID)
	}
}

func ReplyAs(t *testing.T, handler http.Handler, messageID, sessionID, body string) *httptest.ResponseRecorder {
	t.Helper()
	return BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+messageID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": sessionID}, "attempt": 1, "body": body,
	})
}

func AssertAnswered(t *testing.T, name string, response *httptest.ResponseRecorder, messageID string) {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s: reply status=%d body=%s, want 201", name, response.Code, response.Body.String())
	}
	if reply := DecodeBody[model.Message](t, response); reply.InReplyTo == nil || *reply.InReplyTo != messageID {
		t.Fatalf("%s: reply = %#v, want it in %s's thread", name, reply, messageID)
	}
}

func AnswerWhileClockHeld(t *testing.T, what string, request func() *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	var response *httptest.ResponseRecorder
	testwait.Returns(t, what, func() { response = request() })
	return response
}

func CreateIssueMessageWhileClockHeld(
	t *testing.T, handler http.Handler, issueKey string, input map[string]any, login string,
) model.Message {
	t.Helper()
	response := AnswerWhileClockHeld(t, "the message's create on "+issueKey+" to answer", func() *httptest.ResponseRecorder {
		return DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/messages", input, login)
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", response.Code, response.Body.String())
	}
	return DecodeBody[model.Message](t, response)
}
