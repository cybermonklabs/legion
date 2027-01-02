//go:build testhooks

package testserver

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire"
)

func NewFakeListener(t *testing.T, interests map[string][]string, sessions []map[string]any) (string, *apitest.FakeListener) {
	t.Helper()
	if interests == nil {
		interests = map[string][]string{}
	}
	if sessions == nil {
		sessions = []map[string]any{}
	}
	state := &apitest.FakeListener{Interests: interests, Sessions: sessions, Filters: true}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/interests/unsubscribe", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string   `json:"session_id"`
			Topics    []string `json:"topics"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		state.Mu.Lock()
		state.Attempts++
		if state.FailUnsubscribe {
			state.Mu.Unlock()
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		cut := map[string]bool{}
		for _, topic := range body.Topics {
			cut[topic] = true
		}
		next := make([]string, 0, len(state.Interests[body.SessionID]))
		for _, topic := range state.Interests[body.SessionID] {
			if !cut[topic] {
				next = append(next, topic)
			}
		}
		state.Interests[body.SessionID] = next
		state.Calls = append(state.Calls, apitest.UnsubscribeCall{SessionID: body.SessionID, Topics: body.Topics})
		state.Mu.Unlock()
		core.WriteJSON(w, http.StatusOK, map[string][]string{"removed": body.Topics})
	})
	mux.HandleFunc("/v1/interests/", func(w http.ResponseWriter, r *http.Request) {
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/interests/")
		subject := r.URL.Query().Get("subject")
		state.Mu.Lock()
		defer state.Mu.Unlock()
		if sessionID == "" {
			if state.RefuseList != nil && state.RefuseList(w, r.URL.Path) {
				return
			}
			rows := make([]map[string]any, 0, len(state.Interests))
			for _, id := range slices.Sorted(maps.Keys(state.Interests)) {
				topics := state.Interests[id]
				if state.Filters && subject != "" {
					if topics = apitest.ListenerTopicsMatching(topics, subject); len(topics) == 0 {
						continue
					}
				}
				row := map[string]any{"session_id": id, "topics": topics, "updated_at": 1700000000000}
				if lastSeen, ok := state.LastSeen[id]; ok {
					row["last_seen"] = lastSeen
				}
				if state.Stopped[id] {
					row["stopped"] = true
				}
				rows = append(rows, row)
			}
			core.WriteJSON(w, http.StatusOK, rows)
			return
		}
		state.InterestSubjects = append(state.InterestSubjects, subject)
		if state.RefuseInterest != nil {
			state.RefuseInterest(w)
			return
		}
		topics, ok := state.Interests[sessionID]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if state.Filters && subject != "" {
			topics = apitest.ListenerTopicsMatching(topics, subject)
		}
		core.WriteJSON(w, http.StatusOK, map[string]any{"session_id": sessionID, "topics": topics, "updated_at": 1700000000000})
	})
	mux.HandleFunc("/v1/sessions", func(w http.ResponseWriter, r *http.Request) {
		state.Mu.Lock()
		defer state.Mu.Unlock()
		if state.RefuseList != nil && state.RefuseList(w, r.URL.Path) {
			return
		}
		query := r.URL.Query()
		if !state.Filters || !query.Has("ids") {
			core.WriteJSON(w, http.StatusOK, state.Sessions)
			return
		}
		named := map[string]bool{}
		for _, id := range strings.Split(query.Get("ids"), ",") {
			named[strings.TrimSpace(id)] = true
		}
		rows := []map[string]any{}
		for _, session := range state.Sessions {
			if id, _ := session["session_id"].(string); named[id] {
				rows = append(rows, session)
			}
		}
		core.WriteJSON(w, http.StatusOK, rows)
	})
	mux.HandleFunc("GET /v1/sessions/{session}/successors", func(w http.ResponseWriter, r *http.Request) {
		session := r.PathValue("session")
		if state.SuccessorsPending(session) {
			core.WriteJSON(w, http.StatusOK, listenerwire.SessionSuccessors{SessionID: session, Successors: []string{}, ReadPending: true})
			return
		}
		state.Mu.Lock()
		defer state.Mu.Unlock()
		successors, replaced := state.Successors[session]
		if !replaced {
			http.NotFound(w, r)
			return
		}
		core.WriteJSON(w, http.StatusOK, listenerwire.SessionSuccessors{SessionID: session, Successors: successors})
	})
	mux.HandleFunc("/v1/registry/", func(w http.ResponseWriter, r *http.Request) {
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		state.Mu.Lock()
		defer state.Mu.Unlock()
		if state.RefuseRegistry {
			http.Error(w, "listener restarting", http.StatusServiceUnavailable)
			return
		}
		if state.RegistryRefilling != "" {
			AnswerListRefilling(w, state.RegistryRefilling)
			return
		}
		for _, session := range state.Sessions {
			if session["session_id"] == sessionID {
				core.WriteJSON(w, http.StatusOK, session)
				return
			}
		}
		stopped, known := state.StoppedSessions[sessionID]
		if !known || !strings.Contains(r.URL.Query().Get("include"), envoy.StateStopped) {
			core.WriteJSON(w, http.StatusNotFound, listenerwire.NoLiveSessionRefusal{
				Error: "no live session " + sessionID, State: "gone", Handoff: state.HandedOver[sessionID],
			})
			return
		}
		core.WriteJSON(w, http.StatusOK, stopped)
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		line := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			line += "?" + r.URL.RawQuery
		}
		state.Mu.Lock()
		state.Requests = append(state.Requests, line)
		state.Mu.Unlock()
		mux.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	return server.URL, state
}

func NewSubscribersHandler(t *testing.T, database *store.Store, envoyURL string) http.Handler {
	t.Helper()
	return SubscribersHandlerOn(t, database, envoyURL, events.NewBroker())
}

func SubscribersHandlerOn(t *testing.T, database *store.Store, envoyURL string, broker *events.Broker) http.Handler {
	t.Helper()
	documentService := docs.New(docs.Deps{
		Store: database, Events: broker, Origins: apitest.TestOrigins, Settle: 20 * time.Millisecond,
	})
	apitest.ShutDownAtEnd(t, documentService)
	deps, err := api.NewDeps(api.DepsInput{
		Store:       database,
		Identity:    apitest.HeaderIdentity(database),
		AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
		EnvoyURL:    envoyURL,
	})
	if err != nil {
		t.Fatalf("new API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	testcleanup.Add(t, app.MountAPI(mux, t.Context(), deps).Wait)
	return mux
}

func CreateTestIssue(t *testing.T, handler http.Handler, project, title string) string {
	t.Helper()
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": project, "name": project,
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": project, "title": title,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}
