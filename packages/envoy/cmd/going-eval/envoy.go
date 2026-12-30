package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/going/eval"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
)

type fakeEnvoy struct {
	sessions map[string]eval.Session
	listener net.Listener
	server   *http.Server

	mu         sync.Mutex
	dispatch   string
	agentToken string
	replies    sync.WaitGroup
	ctx        context.Context
	cancel     context.CancelFunc
}

func startFakeEnvoy(sessions []eval.Session) (*fakeEnvoy, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the fake Envoy: %w", err)
	}
	f := &fakeEnvoy{sessions: map[string]eval.Session{}, listener: listener}
	for _, session := range sessions {
		f.sessions[session.ID] = session
	}
	f.ctx, f.cancel = context.WithCancel(context.Background())
	f.server = &http.Server{Handler: f, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = f.server.Serve(listener) }()
	return f, nil
}

func (f *fakeEnvoy) url() string {
	return "http://" + f.listener.Addr().String()
}

func (f *fakeEnvoy) answerTo(origin, agentToken string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dispatch, f.agentToken = origin, agentToken
}

func (f *fakeEnvoy) settle(within time.Duration) {
	done := make(chan struct{})
	go func() {
		f.replies.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(within):
	}
}

func (f *fakeEnvoy) close() {
	f.cancel()
	_ = f.server.Close()
	f.replies.Wait()
}

func (f *fakeEnvoy) info(session eval.Session) listenerwire.SessionInfo {
	seen := session.LastSeen.UnixMilli()
	roles := []string{}
	if session.Role != "" {
		roles = append(roles, session.Role)
	}
	return listenerwire.SessionInfo{
		SessionID: session.ID, State: listenerwire.SessionState(session.State), MachineID: "eval-machine", Host: "eval-host",
		Dir: "/work/eval", Title: session.Title, Capabilities: []string{"btw", "aside", "steer"}, Topics: []string{},
		Roles: roles, UpdatedAt: seen, LastSeen: seen, Delivery: "push",
	}
}

func includes(r *http.Request, asked string) bool {
	return slices.Contains(strings.Split(r.URL.Query().Get("include"), ","), asked)
}

func answerJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func (f *fakeEnvoy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/healthz":
		answerJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case r.Method == http.MethodGet && path == "/v1/sessions":
		var ids []string
		if asked := r.URL.Query().Get("ids"); asked != "" {
			ids = strings.Split(asked, ",")
		}
		list := []listenerwire.SessionInfo{}
		for _, session := range f.sessions {
			listed := session.State == dispatchenvoy.StateLive || (session.State == dispatchenvoy.StateUnresponsive && includes(r, "unresponsive"))
			if listed && (ids == nil || slices.Contains(ids, session.ID)) {
				list = append(list, f.info(session))
			}
		}
		slices.SortFunc(list, func(a, b listenerwire.SessionInfo) int { return strings.Compare(a.SessionID, b.SessionID) })
		answerJSON(w, http.StatusOK, list)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/registry/"):
		id := strings.TrimPrefix(path, "/v1/registry/")
		session, ok := f.sessions[id]
		switch {
		case !ok || session.State == dispatchenvoy.StateGone:
			answerJSON(w, http.StatusNotFound, listenerwire.APIError{Error: "no live session " + id})
		case session.State == dispatchenvoy.StateUnresponsive && !includes(r, "unresponsive"):
			answerJSON(w, http.StatusNotFound, map[string]any{
				"error": "no live session " + id, "state": session.State, "last_seen": session.LastSeen.UnixMilli(),
			})
		default:
			answerJSON(w, http.StatusOK, f.info(session))
		}
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/roles/"):
		answerJSON(w, http.StatusNotFound, listenerwire.APIError{Error: "no holder for role " + strings.TrimPrefix(path, "/v1/roles/")})
	case r.Method == http.MethodGet && (path == "/v1/legion/agents" || strings.HasPrefix(path, "/v1/legion/agents/roles/")):
		answerJSON(w, http.StatusOK, map[string]any{"entries": []any{}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/legion/agents/sessions/"):
		answerJSON(w, http.StatusNotFound, listenerwire.APIError{Error: "unknown legion agent " + strings.TrimPrefix(path, "/v1/legion/agents/sessions/")})
	case r.Method == http.MethodGet && path == "/v1/interests/":
		answerJSON(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/v1/interests/"):
		http.NotFound(w, r)
	case r.Method == http.MethodPost && path == "/v1/interests/unsubscribe":
		var body struct {
			Topics []string `json:"topics"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		answerJSON(w, http.StatusOK, map[string]any{"removed": body.Topics})
	case r.Method == http.MethodPost && path == "/v1/messages/send":
		f.send(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeEnvoy) send(w http.ResponseWriter, r *http.Request) {
	var request listenerwire.SendRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		answerJSON(w, http.StatusBadRequest, listenerwire.APIError{Error: "the send is no JSON"})
		return
	}
	session, ok := f.sessions[request.TargetSession]
	if !ok || session.State == dispatchenvoy.StateGone {
		answerJSON(w, http.StatusNotFound, listenerwire.APIError{Error: "no live session " + request.TargetSession})
		return
	}
	answerJSON(w, http.StatusOK, map[string]any{
		"event_id":        fmt.Sprintf("eval-%d", time.Now().UnixNano()),
		"recipient":       session.ID,
		"recipient_state": session.State,
		"state":           "connected",
	})
	if session.StatusReply == "" {
		return
	}
	message, attempt := "", 0
	if request.DirectSend != nil {
		message, attempt = request.DirectSend.MessageID, request.DirectSend.Attempt
	}
	if message == "" && request.Payload != nil {
		var frame struct {
			Event struct {
				Payload struct {
					ID string `json:"id"`
				} `json:"payload"`
			} `json:"event"`
			Delivery struct {
				Attempt int `json:"attempt"`
			} `json:"delivery"`
		}
		if json.Unmarshal([]byte(*request.Payload), &frame) == nil {
			message, attempt = frame.Event.Payload.ID, frame.Delivery.Attempt
		}
	}
	if message == "" || attempt < 1 {
		return
	}
	f.replies.Add(1)
	go func() {
		defer f.replies.Done()
		f.reply(session, message, attempt)
	}()
}

func (f *fakeEnvoy) reply(session eval.Session, message string, attempt int) {
	f.mu.Lock()
	origin, token := f.dispatch, f.agentToken
	f.mu.Unlock()
	if origin == "" {
		return
	}
	body, _ := json.Marshal(map[string]any{
		"actor":   map[string]string{"kind": "session", "id": session.ID},
		"attempt": attempt,
		"body":    session.StatusReply,
	})
	for range 20 {
		select {
		case <-f.ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
		request, err := http.NewRequestWithContext(f.ctx, http.MethodPost, origin+"/api/v1/messages/"+message+"/reply", bytes.NewReader(body))
		if err != nil {
			return
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", origin)
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			continue
		}
		_ = response.Body.Close()
		if response.StatusCode == http.StatusOK || response.StatusCode == http.StatusCreated {
			return
		}
	}
}
