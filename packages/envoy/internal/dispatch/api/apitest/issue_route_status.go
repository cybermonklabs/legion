//go:build testhooks

package apitest

import (
	"context"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
)

// FakeRoster is the live sessions, each with the roles that it holds, of the Envoy that On makes. Lookups counts
// the lists of sessions.
type FakeRoster struct {
	mu        sync.Mutex
	envoy     *envoytest.Envoy
	sessions  map[string][]string
	Lookups   atomic.Int32
	Down      atomic.Bool
	Refilling atomic.Bool
}

func rosterSession(id string, roles []string) envoytest.Session {
	session := envoytest.Live(id, "worker "+id)
	session.Roles = roles
	return session
}

func (r *FakeRoster) Set(sessionID string, roles ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions == nil {
		r.sessions = map[string][]string{}
	}
	r.sessions[sessionID] = roles
	if r.envoy != nil {
		r.envoy.Set(rosterSession(sessionID, roles))
	}
}

func (r *FakeRoster) End(sessionID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.sessions, sessionID)
	if r.envoy != nil {
		r.envoy.Forget(sessionID)
	}
}

// On is the Envoy that the roster's sessions are on.
func (r *FakeRoster) On(t *testing.T) *envoytest.Envoy {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.envoy != nil {
		return r.envoy
	}
	r.envoy = envoytest.New(t)
	for id, roles := range r.sessions {
		r.envoy.Set(rosterSession(id, roles))
	}
	r.envoy.Before(func(_ context.Context, call envoytest.Call) error {
		if call.Ask == envoytest.AskEverySession {
			r.Lookups.Add(1)
		}
		switch {
		case r.Down.Load():
			return envoytest.Unavailable("the listener is restarting")
		case r.Refilling.Load():
			return envoytest.Refilling(7 * time.Second)
		}
		return nil
	})
	return r.envoy
}

type RoutedIssue struct {
	Key               string  `json:"key"`
	Route             *string `json:"route"`
	RouteStatus       *string `json:"route_status"`
	RouteHolder       *string `json:"route_holder"`
	RouteStatusReason *string `json:"route_status_reason"`
}

func ReachText(status, holder *string) string {
	text := func(value *string) string {
		if value == nil {
			return "null"
		}
		return *value
	}
	return text(status) + " " + text(holder)
}

func RoutedIssueKey(t *testing.T, handler http.Handler, route string) string {
	t.Helper()
	project := DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice")
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": "TEST", "title": "Routed work", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := DecodeBody[RoutedIssue](t, created).Key
	if route != "" {
		ChangeIssue(t, handler, key, map[string]string{"route": route}, "alice")
	}
	if pinned := DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
		t.Fatalf("pin %s: status=%d body=%s", key, pinned.Code, pinned.Body.String())
	}
	return key
}
