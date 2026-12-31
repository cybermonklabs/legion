//go:build testhooks

package testserver

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func CloseReportedTask(t *testing.T, f TaskSettlementFixture, task, attempt string) workflowstore.TaskRelease {
	t.Helper()
	closed := apitest.DecodeBody[workflowstore.TaskRelease](t, apitest.WantStatus(t, "close the exact held task",
		f.Call(t, http.MethodPost, "/tasks/"+task+"/release/close", f.Daemon, map[string]string{"team_run": f.Team, "attempt": attempt}), http.StatusOK))
	if closed.ClosedAt == nil || closed.ReleaseID == "" || !slices.Equal(closed.Launches, []workflowstore.LaunchEnd{{Attempt: attempt, Number: 1}}) {
		t.Fatalf("close did not identify the exact launch to end: %+v", closed)
	}
	return closed
}
