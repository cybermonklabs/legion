//go:build testhooks

package apitest

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func E4Rename(t *testing.T, issue, title string, needs ...int) agentwire.PlanChange {
	t.Helper()
	change := CommandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"title": title})
	change.Needs = needs
	return change
}

func E4IssueTitle(t *testing.T, mux http.Handler, issue, login, want string) {
	t.Helper()
	res := DispatchRequest(t, mux, http.MethodGet, "/api/v2/issues/"+issue, nil, login)
	if res.Code != http.StatusOK || DecodeBody[struct{ Title string }](t, res).Title != want {
		t.Fatalf("read %s as %s: %d %s; want title %q", issue, login, res.Code, res.Body, want)
	}
}
