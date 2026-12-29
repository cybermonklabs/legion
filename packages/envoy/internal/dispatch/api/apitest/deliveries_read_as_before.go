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
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

type ReadAsBeforeCommentReads struct {
	V1, V2 map[string]json.RawMessage
}

func ReadDecoded[T any](t *testing.T, handler http.Handler, target string) T {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return DecodeBody[T](t, response)
}

const ReadAsBeforeLastSeen = 1762000000000

const (
	ReadAsBeforeStopped    = "stopped"
	ReadAsBeforeGone       = "gone"
	ReadAsBeforeUnreadable = "unreadable"
)

const (
	ReadAsBeforeNoReceiver       = "no_receiver"
	ReadAsBeforeAnswersStopped   = "stopped"
	ReadAsBeforeDuplicate        = "duplicate"
	ReadAsBeforeDuplicateStopped = "duplicate of a stopped session"
	ReadAsBeforeKept             = "kept"
	ReadAsBeforeNoLiveSession    = "no live session"
	ReadAsBeforeRoleNotKept      = "role not kept"
	ReadAsBeforeOutage           = "outage"
	ReadAsBeforeMaybeStored      = "maybe stored"
	ReadAsBeforeModeRefused      = "mode refused"
	ReadAsBeforeOtherAnswer      = "other"
	ReadAsBeforeOncePerKey       = "once per key"
	ReadAsBeforeSilent           = "silent"
)

type ReadAsBeforeSession struct {
	Title        string
	Capabilities []string
	Registry     string
	Answer       string
}

type ReadAsBeforeListener struct {
	Url      string
	sessions map[string]ReadAsBeforeSession
	roles    map[string]string
	Calls    ListenerCalls

	mu     sync.Mutex
	gates  map[string]chan struct{}
	stalls []readAsBeforeStall
	keys   map[string]bool
}

type readAsBeforeStall struct {
	body    string
	attempt int
	release chan struct{}
}

func NewReadAsBeforeListener(t *testing.T, sessions map[string]ReadAsBeforeSession, roles map[string]string) *ReadAsBeforeListener {
	t.Helper()
	listener := &ReadAsBeforeListener{sessions: sessions, roles: roles, gates: map[string]chan struct{}{}, keys: map[string]bool{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer listener.Calls.Took()()
		if r.Method == http.MethodGet {
			listener.mu.Lock()
			gate := listener.gates[r.URL.Path]
			listener.mu.Unlock()
			if gate != nil {
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
			}
		}
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			listener.writeRegistry(w, r)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
			listener.writeRole(w, strings.TrimPrefix(r.URL.Path, "/v1/roles/"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			rows := []map[string]any{}
			for id, session := range sessions {
				if session.Registry == "" {
					rows = append(rows, ReadAsBeforeLiveRow(id, session))
				}
			}
			_ = json.NewEncoder(w).Encode(rows)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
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

func ReadAsBeforeLiveRow(id string, session ReadAsBeforeSession) map[string]any {
	return map[string]any{
		"session_id": id, "title": session.Title, "machine_id": "m1", "host": "m1",
		"capabilities": session.Capabilities, "topics": []string{}, "roles": []string{},
		"last_seen": ReadAsBeforeLastSeen, "state": envoy.StateLive,
	}
}

func (l *ReadAsBeforeListener) writeRegistry(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
	session, known := l.sessions[id]
	withStopped := slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), envoy.StateStopped)
	switch {
	case session.Registry == ReadAsBeforeUnreadable:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"service starting"}`))
	case !known || session.Registry == ReadAsBeforeGone || (session.Registry == ReadAsBeforeStopped && !withStopped):
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + id + `","state":"gone"}`))
	case session.Registry == ReadAsBeforeStopped:
		_ = json.NewEncoder(w).Encode(map[string]any{
			"session_id": id, "state": envoy.StateStopped, "last_seen": ReadAsBeforeLastSeen,
			"title": session.Title, "capabilities": session.Capabilities, "topics": []string{},
		})
	default:
		_ = json.NewEncoder(w).Encode(ReadAsBeforeLiveRow(id, session))
	}
}

func (l *ReadAsBeforeListener) writeRole(w http.ResponseWriter, role string) {
	holder, held := l.roles[role]
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no holder for role ` + role + `","reason":"unclaimed"}`))
		return
	}
	session := l.sessions[holder]
	_ = json.NewEncoder(w).Encode(map[string]any{
		"role": role, "holder": holder, "title": session.Title, "capabilities": session.Capabilities,
		"holder_state": envoy.StateLive, "last_seen": ReadAsBeforeLastSeen,
	})
}

func (l *ReadAsBeforeListener) writeSend(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var send listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
		t.Errorf("decode a send: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	attempt := 0
	if send.Payload != nil {
		var frame struct {
			Delivery struct {
				Attempt int `json:"attempt"`
			} `json:"delivery"`
		}
		if err := json.Unmarshal([]byte(*send.Payload), &frame); err != nil {
			t.Errorf("decode the frame of a send: %v", err)
		}
		attempt = frame.Delivery.Attempt
	}
	if release := l.stalled(send.Message, attempt); release != nil {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
	}
	target := send.TargetSession
	session := l.sessions[target]
	if send.ConnectedOnly && session.Registry == ReadAsBeforeStopped {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":"the session is stopped"}`))
		return
	}
	envelope := "envelope-" + target + "-" + strconv.Itoa(attempt)
	answer := map[string]any{
		"event_id": envelope, "recipient": target, "recipient_state": envoy.StateLive, "state": envoy.SendStateConnected,
	}
	switch session.Answer {
	case ReadAsBeforeNoReceiver:
		answer["state"] = "no_receiver"
		delete(answer, "recipient_state")
	case ReadAsBeforeAnswersStopped:
		answer["state"], answer["recipient_state"] = envoy.SendStateStopped, envoy.StateGone
	case ReadAsBeforeDuplicate:
		answer["duplicate"] = true
	case ReadAsBeforeDuplicateStopped:
		answer["state"], answer["recipient_state"], answer["duplicate"] = envoy.SendStateStopped, envoy.StateGone, true
	case ReadAsBeforeOncePerKey:
		l.mu.Lock()
		repeat := l.keys[target+" "+send.IdempotencyKey]
		l.keys[target+" "+send.IdempotencyKey] = true
		l.mu.Unlock()
		if repeat {
			answer["duplicate"] = true
		}
	case ReadAsBeforeKept:
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": "kept-" + envelope, "recipient": target, "holder": "s-took-the-role",
			"kept": true, "kept_until": ReadAsBeforeLastSeen,
		})
		return
	case ReadAsBeforeNoLiveSession:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ` + target + `","state":"gone"}`))
		return
	case ReadAsBeforeRoleNotKept:
		w.WriteHeader(http.StatusNotFound)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "no holder for role " + send.Role + "; nothing was kept, because the send names no source_session: " +
				"a kept copy that no session took within its hour would expire with no notice to its sender",
			"reason": "unclaimed", "code": listenerwire.CodeRoleNotKept,
		})
		return
	case ReadAsBeforeOutage:
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"service starting"}`))
		return
	case ReadAsBeforeMaybeStored:
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": "the stream did not acknowledge the publish", "code": listenerwire.CodeMaybeStored,
		})
		return
	case ReadAsBeforeModeRefused:
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"session ` + target + ` (` + session.Title + `) does not advertise steer"}`))
		return
	case ReadAsBeforeOtherAnswer:
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"message is required"}`))
		return
	case ReadAsBeforeSilent:
		defer l.Calls.Holding()()
		<-r.Context().Done()
		return
	}
	_ = json.NewEncoder(w).Encode(answer)
}

func (l *ReadAsBeforeListener) HoldLookups(t *testing.T, path string) func() {
	t.Helper()
	gate := make(chan struct{})
	l.mu.Lock()
	l.gates[path] = gate
	l.mu.Unlock()
	release := sync.OnceFunc(func() {
		l.mu.Lock()
		delete(l.gates, path)
		l.mu.Unlock()
		close(gate)
	})
	testcleanup.Add(t, release)
	return release
}

func (l *ReadAsBeforeListener) Stall(t *testing.T, body string, attempt int) func() {
	t.Helper()
	stall := readAsBeforeStall{body: body, attempt: attempt, release: make(chan struct{})}
	l.mu.Lock()
	l.stalls = append(l.stalls, stall)
	l.mu.Unlock()
	release := sync.OnceFunc(func() { close(stall.release) })
	testcleanup.Add(t, release)
	return release
}

func (l *ReadAsBeforeListener) stalled(body string, attempt int) <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, stall := range l.stalls {
		if stall.body == body && (stall.attempt == 0 || stall.attempt == attempt) {
			return stall.release
		}
	}
	return nil
}
