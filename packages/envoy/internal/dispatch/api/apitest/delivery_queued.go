//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type FakeSession struct {
	Title        string
	Capabilities []string
	Stopped      bool
	crashed      bool
	DropsSends   bool
	Hold         *SendHold
}

type SendHold struct {
	Arrived, Release chan struct{}
	once, freed      sync.Once
}

func (h *SendHold) Free() { h.freed.Do(func() { close(h.Release) }) }

type queueingListener struct {
	Url               string
	sessions          map[string]FakeSession
	mu                sync.Mutex
	sends             []map[string]any
	refused           []map[string]any
	stoppedReads      int
	registryOnlyReads int
}

const StoppedLastSeen = 1762000000000

func NewQueueingListener(t *testing.T, sessions map[string]FakeSession) *queueingListener {
	t.Helper()
	listener := &queueingListener{sessions: sessions}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			listener.writeSessions(w)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			listener.writeRegistry(w, r)
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/send/routine-v1"):
			if r.URL.Path == "/v1/messages/send/routine-v1" {
				w.Header().Set("Envoy-Routine-Delivery", "1")
			}
			listener.writeSend(t, w, r)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, server.Close)
	listener.Url = server.URL
	return listener
}

func (l *queueingListener) AddSession(id string, session FakeSession) {
	l.sessions[id] = session
}

func LiveRow(id string, session FakeSession) map[string]any {
	return map[string]any{
		"session_id": id, "title": session.Title, "machine_id": "m1", "host": "m1",
		"capabilities": session.Capabilities, "topics": []string{}, "roles": []string{},
		"last_seen": StoppedLastSeen, "state": envoy.StateLive,
	}
}

func (l *queueingListener) writeSessions(w http.ResponseWriter) {
	rows := []map[string]any{}
	for id, session := range l.sessions {
		if !session.Stopped {
			rows = append(rows, LiveRow(id, session))
		}
	}
	_ = json.NewEncoder(w).Encode(rows)
}

func (l *queueingListener) writeRegistry(w http.ResponseWriter, r *http.Request) {
	sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
	withStopped := slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), envoy.StateStopped)
	l.mu.Lock()
	if withStopped {
		l.stoppedReads++
	} else {
		l.registryOnlyReads++
	}
	l.mu.Unlock()
	session, known := l.sessions[sessionID]
	if !known || (session.Stopped && !withStopped) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + sessionID + `","state":"gone"}`))
		return
	}
	if !session.Stopped {
		_ = json.NewEncoder(w).Encode(LiveRow(sessionID, session))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"session_id": sessionID, "state": envoy.StateStopped, "last_seen": StoppedLastSeen,
		"title": session.Title, "capabilities": session.Capabilities, "topics": []string{},
	})
}

func (l *queueingListener) writeSend(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()
	var request map[string]any
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		t.Errorf("decode a send: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	target, _ := request["target_session"].(string)
	session, known := l.sessions[target]
	if !known {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + target + `","state":"gone"}`))
		return
	}
	stopped := session.Stopped || session.crashed
	if stopped && request["connected_only"] == true {
		l.mu.Lock()
		l.refused = append(l.refused, request)
		l.mu.Unlock()
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"the session is stopped"}`))
		return
	}
	l.mu.Lock()
	l.sends = append(l.sends, request)
	l.mu.Unlock()
	if session.DropsSends {
		panic(http.ErrAbortHandler)
	}
	if session.Hold != nil {
		session.Hold.once.Do(func() { close(session.Hold.Arrived) })
		<-session.Hold.Release
	}
	answer := map[string]any{
		"event_id": "envelope-" + target, "recipient": target,
		"recipient_state": envoy.StateLive, "state": envoy.SendStateConnected,
	}
	if stopped {
		answer["state"], answer["last_seen"] = envoy.SendStateStopped, StoppedLastSeen
	}
	if session.Stopped {
		answer["recipient_state"] = envoy.StateGone
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (l *queueingListener) SentTo(target string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sendsFor(l.sends, target)
}

func (l *queueingListener) RefusedFor(target string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	return sendsFor(l.refused, target)
}

func sendsFor(record []map[string]any, target string) []map[string]any {
	took := []map[string]any{}
	for _, send := range record {
		if send["target_session"] == target {
			took = append(took, send)
		}
	}
	return took
}

func (l *queueingListener) Reads() (stopped, registryOnly int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stoppedReads, l.registryOnlyReads
}

func StoppedAndLive(t *testing.T) *queueingListener {
	t.Helper()
	modes := []string{"aside", "btw", "steer"}
	return NewQueueingListener(t, map[string]FakeSession{
		"s1":      {Title: "planner", Capabilities: modes, Stopped: true},
		"s2":      {Title: "tester", Capabilities: modes},
		"crashed": {Title: "crashed", Capabilities: modes, crashed: true},
	})
}
