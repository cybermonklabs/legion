//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type RoleRouteListener struct {
	Mu         sync.Mutex
	Holders    map[string]string
	Lapsed     map[string]bool
	successors map[string][]string
	principals map[string]string
	Silent     bool
	Keeps      bool
	pending    bool
	Server     *httptest.Server
}

func NewRoleRouteListener(t *testing.T) *RoleRouteListener {
	t.Helper()
	listener := &RoleRouteListener{Holders: map[string]string{}, Lapsed: map[string]bool{}, successors: map[string][]string{}, principals: map[string]string{}}
	listener.Server = httptest.NewServer(http.HandlerFunc(listener.Serve))
	testcleanup.Add(t, listener.Server.Close)
	return listener
}

func (l *RoleRouteListener) Claim(role, session string, live bool) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.Holders[role] = session
	l.Lapsed[session] = !live
}

func (l *RoleRouteListener) Replace(previous, successor string) {
	l.ReplaceAs(previous, successor, "")
}

func (l *RoleRouteListener) ReplaceAs(previous, successor, principal string) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.successors[previous] = append(l.successors[previous], successor)
	l.principals[previous] = principal
}

func (l *RoleRouteListener) Silence() {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.Silent = true
}

func (l *RoleRouteListener) Hold() {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.pending = true
}

func (l *RoleRouteListener) Release() {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	l.pending = false
}

func (l *RoleRouteListener) Serve(w http.ResponseWriter, r *http.Request) {
	l.Mu.Lock()
	defer l.Mu.Unlock()
	record := func(session string) map[string]any {
		state := "live"
		if l.Lapsed[session] {
			state = "unresponsive"
		}
		return map[string]any{"session_id": session, "title": session, "capabilities": []string{"btw", "steer", "aside"}, "state": state}
	}
	successorsOf, readsSuccessors := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors")
	readsSuccessors = readsSuccessors && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/sessions/")
	switch {
	case (readsSuccessors || r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/")) && l.Silent:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"envoy: the message bus did not answer: timeout"}`))
	case readsSuccessors && l.pending:
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": successorsOf, "successors": []string{}, "read_pending": true})
	case readsSuccessors:
		successors := append([]string{}, l.successors[successorsOf]...)
		_ = json.NewEncoder(w).Encode(map[string]any{"session_id": successorsOf, "principal": l.principals[successorsOf], "successors": successors})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
		role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		holder, claimed := l.Holders[role]
		switch {
		case !claimed:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "no holder for role " + role, "reason": "unclaimed"})
		case l.Lapsed[holder]:
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": "role " + role + " holder " + holder + " is unresponsive", "reason": "holder_lapsed",
				"holder": holder, "holder_state": "unresponsive", "claim_released": false,
			})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{
				"role": role, "holder": holder, "title": holder, "capabilities": []string{"btw", "steer", "aside"}, "holder_state": "live",
			})
		}
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		_ = json.NewEncoder(w).Encode(record(strings.TrimPrefix(r.URL.Path, "/v1/registry/")))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		rows := []map[string]any{}
		for session := range l.Lapsed {
			rows = append(rows, record(session))
		}
		_ = json.NewEncoder(w).Encode(rows)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/interests/":
		_, _ = w.Write([]byte(`[]`))
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var input struct {
			TargetSession  string `json:"target_session"`
			IdempotencyKey string `json:"idempotency_key"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": "envelope-" + input.IdempotencyKey, "recipient": input.TargetSession, "state": "connected",
		})
	case l.Keeps && r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{"event_id": "kept-1", "kept": true, "kept_reason": "unclaimed", "kept_until": 1793003600000})
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"not found"}`))
	}
}

func ReplyRefused(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"REPLY_FORBIDDEN"`) {
		t.Fatalf("%s: status=%d body=%s, want 403 REPLY_FORBIDDEN", what, response.Code, response.Body.String())
	}
}

type RoleRouteMessageReply struct {
	ID        string      `json:"id"`
	Body      string      `json:"body"`
	Author    model.Actor `json:"author"`
	InReplyTo *string     `json:"in_reply_to"`
	Duplicate bool        `json:"duplicate"`
}
