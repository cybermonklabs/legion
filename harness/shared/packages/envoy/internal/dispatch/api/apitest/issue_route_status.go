//go:build testhooks

package apitest

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
)

type FakeRoster struct {
	Mu        sync.Mutex
	Sessions  map[string][]string
	Lookups   atomic.Int32
	Down      atomic.Bool
	Refilling atomic.Bool
}

func (r *FakeRoster) Set(sessionID string, roles ...string) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	if r.Sessions == nil {
		r.Sessions = map[string][]string{}
	}
	r.Sessions[sessionID] = append([]string{}, roles...)
}

func (r *FakeRoster) End(sessionID string) {
	r.Mu.Lock()
	defer r.Mu.Unlock()
	delete(r.Sessions, sessionID)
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
	created := DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": "Routed work", "force": true,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	key := DecodeBody[RoutedIssue](t, created).Key
	if route != "" {
		routed := DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"route": route}, "alice")
		if routed.Code != http.StatusOK {
			t.Fatalf("route %s to %s: status=%d body=%s", key, route, routed.Code, routed.Body.String())
		}
	}
	if pinned := DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
		t.Fatalf("pin %s: status=%d body=%s", key, pinned.Code, pinned.Body.String())
	}
	return key
}
