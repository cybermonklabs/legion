//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (tour *RouteTour) AgentToken(t *testing.T) string {
	t.Helper()
	created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "a token the tour holds", "scopes": []string{},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("mint an agent token: %d %s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created).ID
}

func (tour *RouteTour) PinIssue(t *testing.T) string {
	t.Helper()
	key := tour.Issue(t).Key
	if pinned := apitest.DispatchRequest(t, tour.Handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{
		"pinned": true,
	}, "alice"); pinned.Code != http.StatusOK {
		t.Fatalf("pin issue %s: %d %s", key, pinned.Code, pinned.Body.String())
	}
	return key
}

func (tour *RouteTour) ThreadVersion(t *testing.T, root string) int64 {
	t.Helper()
	var version int64
	if err := tour.Database.Pool.QueryRow(t.Context(),
		`select version from user_threads where login = 'alice' and thread_id = $1`, root).Scan(&version); err != nil {
		t.Fatalf("read the version of alice's thread %s: %v", root, err)
	}
	return version
}
