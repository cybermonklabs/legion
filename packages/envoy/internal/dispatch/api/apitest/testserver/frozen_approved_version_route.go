//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func frozenTakeImplementer(t *testing.T, rig TaskWorkflowRig, team, taskKey string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(taskKey)+"/take",
		rig.Daemon, apitest.TakeTaskBody(team, uuid.NewString(), rig.Revision(t, "work")))
}

func FrozenRefuseEarlyTake(t *testing.T, rig TaskWorkflowRig, team, taskKey, marker, reason string) {
	t.Helper()
	response := frozenTakeImplementer(t, rig, team, taskKey)
	if response.Code == http.StatusOK {
		t.Fatalf("%s: Dispatch granted implementer work before approval (%s): %s", marker, reason, response.Body.String())
	}
	apitest.WantStatus(t, "refuse the pending implementation", response, http.StatusConflict)
	if code, reason := RefusalOf(t, response); !strings.Contains(reason, "still needs its spec approval") {
		t.Fatalf("expected approval-specific conflict for %s: %s %s", marker, code, reason)
	}
	if got := rig.Snapshot(t); len(got.Attempts) != 0 {
		t.Fatalf("%s: Dispatch persisted an implementer attempt before approval (%s): %+v", marker, reason, got.Attempts)
	}
}

func FrozenConfirmImplementer(t *testing.T, rig TaskWorkflowRig, team, taskKey string) {
	t.Helper()
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the approved implementation",
		frozenTakeImplementer(t, rig, team, taskKey), http.StatusOK))
	if grant.Attempt == "" || grant.TeamRun != team {
		t.Fatalf("implementation take = %+v, want an attempt for team %s", grant, team)
	}
	attempt := grant.Attempt
	worker := rig.Worker(t, "session-frozen-version-implementer")
	rig.Confirm(t, attempt, team, worker)
	got := rig.Snapshot(t)
	if len(got.Attempts) != 1 || got.Attempts[0].ID != attempt || len(got.Attempts[0].Launches) != 1 ||
		got.Attempts[0].Launches[0].Session != worker.Token {
		t.Fatalf("confirmed implementation launch absent from Dispatch: %+v", got.Attempts)
	}
}
