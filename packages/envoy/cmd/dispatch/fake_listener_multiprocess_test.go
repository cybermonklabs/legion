//go:build multiprocess && testhooks

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type listenerRoute string

const (
	listenerRegistry listenerRoute = "GET /v1/registry/{session_id}"
	listenerSessions listenerRoute = "GET /v1/sessions"
	listenerSend     listenerRoute = "POST /v1/messages/send"
)

type listenerSession struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Roles        []string `json:"roles"`
	Capabilities []string `json:"capabilities"`
}

type listenerSendRecord struct {
	Key, Recipient, Urgency string
	Duplicate               bool
}

type heldRequest struct {
	route   listenerRoute
	subject string
	gone    <-chan struct{}
}

type listenerHold struct {
	arrived chan heldRequest
	release chan struct{}
	once    sync.Once
}

func (h *listenerHold) Release() { h.once.Do(func() { close(h.release) }) }

func (h *listenerHold) released() bool {
	select {
	case <-h.release:
		return true
	default:
		return false
	}
}

func (h *listenerHold) next(t *testing.T, what string) heldRequest {
	t.Helper()
	return testwait.Receive(t, what+" to reach the listener", h.arrived)
}

func requireAbandoned(t *testing.T, held ...heldRequest) {
	t.Helper()
	for _, request := range held {
		testwait.Receive(t, fmt.Sprintf("the caller of %s %s to go away", request.route, request.subject), request.gone)
	}
}

type fakeListener struct {
	server *httptest.Server

	mu             sync.Mutex
	sessions       []listenerSession
	sessionLists   int
	answered       []listenerSendRecord
	holds          map[listenerRoute]*listenerHold
	takeOverFrom   time.Time
	takeOverPhases [4]time.Duration
	takeOverReads  map[string]int
	gateMet        map[string]time.Time
}

func startFakeListener(t *testing.T, sessions ...listenerSession) *fakeListener {
	t.Helper()
	f := &fakeListener{
		sessions: sessions, holds: map[listenerRoute]*listenerHold{},
		takeOverReads: map[string]int{}, gateMet: map[string]time.Time{},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() {
		f.mu.Lock()
		for _, hold := range f.holds {
			hold.Release()
		}
		f.mu.Unlock()
		f.server.Close()
	})
	return f
}

func (f *fakeListener) processEnv() map[string]string {
	return map[string]string{"ENVOY_URL": f.server.URL}
}

const quickMaintenanceSweep = 2 * time.Second

func (f *fakeListener) quickSweepEnv() map[string]string {
	env := f.processEnv()
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = quickMaintenanceSweep.String()
	return env
}

func (f *fakeListener) setSessions(sessions ...listenerSession) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = sessions
}

func (f *fakeListener) sessionListings() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessionLists
}

func (f *fakeListener) hold(route listenerRoute) *listenerHold {
	hold := &listenerHold{arrived: make(chan heldRequest, 64), release: make(chan struct{})}
	f.mu.Lock()
	defer f.mu.Unlock()
	if previous := f.holds[route]; previous != nil {
		previous.Release()
	}
	f.holds[route] = hold
	return hold
}

func (f *fakeListener) sendsUnder(key string) []listenerSendRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sends []listenerSendRecord
	for _, send := range f.answered {
		if send.Key == key {
			sends = append(sends, send)
		}
	}
	return sends
}

type listenerTakeOverPhase int

const (
	takeOverOver listenerTakeOverPhase = iota
	takeOverRefusing
	takeOverStarting
	takeOverHandingOver
	takeOverUnknown
)

func (f *fakeListener) takeOver(refuse, starting, handingOver, unknown time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeOverFrom = time.Now()
	f.takeOverPhases = [4]time.Duration{refuse, starting, handingOver, unknown}
}

func (f *fakeListener) endTakeOver() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeOverFrom = time.Time{}
}

func (f *fakeListener) takeOverPhase(key string) listenerTakeOverPhase {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.takeOverFrom.IsZero() {
		return takeOverOver
	}
	elapsed := time.Since(f.takeOverFrom)
	for index, phase := range []listenerTakeOverPhase{takeOverRefusing, takeOverStarting, takeOverHandingOver, takeOverUnknown} {
		if elapsed -= f.takeOverPhases[index]; elapsed < 0 {
			return phase
		}
		if phase == takeOverHandingOver {
			met, ok := f.gateMet[key]
			if !ok {
				return takeOverHandingOver
			}
			elapsed = min(elapsed, time.Since(met))
		}
	}
	return takeOverOver
}

func (f *fakeListener) readsDuringTakeOver(sessionID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.takeOverReads[sessionID]
}

func (f *fakeListener) metStartingGate(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.gateMet[key].IsZero()
}

func answerStarting(w http.ResponseWriter) {
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "service starting"})
}

func (f *fakeListener) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	routine := r.URL.Path == "/v1/messages/send/routine-v1"
	if routine {
		w.Header().Set("Envoy-Routine-Delivery", "1")
	}
	sending := r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || routine)
	var send struct {
		TargetSession  string `json:"target_session"`
		IdempotencyKey string `json:"idempotency_key"`
		Urgency        string `json:"urgency"`
	}
	if sending {
		if err := json.Unmarshal(body, &send); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
	}
	phase := f.takeOverPhase(send.IdempotencyKey)
	if phase != takeOverOver && phase != takeOverHandingOver &&
		r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
		f.mu.Lock()
		f.takeOverReads[strings.TrimPrefix(r.URL.Path, "/v1/registry/")]++
		f.mu.Unlock()
	}
	switch phase {
	case takeOverRefusing:
		if connection, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = connection.Close()
		}
		return
	case takeOverStarting:
		answerStarting(w)
		return
	case takeOverHandingOver:
		if sending {
			f.mu.Lock()
			if f.gateMet[send.IdempotencyKey].IsZero() {
				f.gateMet[send.IdempotencyKey] = time.Now()
			}
			f.mu.Unlock()
			answerStarting(w)
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		if !f.await(listenerRegistry, sessionID, r) {
			return
		}
		session, ok := f.session(sessionID)
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + sessionID})
			return
		}
		_ = json.NewEncoder(w).Encode(session)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		if !f.await(listenerSessions, "", r) {
			return
		}
		f.mu.Lock()
		f.sessionLists++
		sessions := f.sessions
		f.mu.Unlock()
		if sessions == nil {
			sessions = []listenerSession{}
		}
		_ = json.NewEncoder(w).Encode(sessions)
	case sending:
		if !f.await(listenerSend, send.IdempotencyKey, r) {
			return
		}
		if _, ok := f.session(send.TargetSession); !ok || phase == takeOverUnknown {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + send.TargetSession})
			return
		}
		f.mu.Lock()
		duplicate := false
		for _, prior := range f.answered {
			duplicate = duplicate || (prior.Key == send.IdempotencyKey && prior.Recipient == send.TargetSession)
		}
		f.answered = append(f.answered, listenerSendRecord{
			Key: send.IdempotencyKey, Recipient: send.TargetSession, Urgency: send.Urgency, Duplicate: duplicate,
		})
		envelope := fmt.Sprintf("envelope-%d", len(f.answered))
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": envelope, "recipient": send.TargetSession, "duplicate": duplicate,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeListener) await(route listenerRoute, subject string, r *http.Request) bool {
	f.mu.Lock()
	hold := f.holds[route]
	f.mu.Unlock()
	if hold == nil || hold.released() {
		return true
	}
	hold.arrived <- heldRequest{route: route, subject: subject, gone: r.Context().Done()}
	select {
	case <-hold.release:
		return r.Context().Err() == nil
	case <-r.Context().Done():
		return false
	}
}

func (f *fakeListener) session(sessionID string) (listenerSession, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, session := range f.sessions {
		if session.SessionID == sessionID {
			return session, true
		}
	}
	return listenerSession{}, false
}
