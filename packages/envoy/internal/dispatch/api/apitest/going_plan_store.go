//go:build testhooks

package apitest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
)

func E4Rename(t *testing.T, issue, title string, needs ...int) agentwire.PlanChange {
	t.Helper()
	args, err := json.Marshal(map[string]string{"issue": issue, "title": title})
	if err != nil {
		t.Fatal(err)
	}
	return agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: args, Needs: needs}
}

func E4IssueTitle(t *testing.T, mux http.Handler, issue, login, want string) {
	t.Helper()
	res := DispatchRequest(t, mux, http.MethodGet, "/api/v2/issues/"+issue, nil, login)
	if res.Code != http.StatusOK || DecodeBody[struct{ Title string }](t, res).Title != want {
		t.Fatalf("read %s as %s: %d %s; want title %q", issue, login, res.Code, res.Body, want)
	}
}
