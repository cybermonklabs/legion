//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

// confirmAuthor confirms attempt's first launch as confirm does, and names worker as the launch's
// agent. A native launch always names its agent: the daemon's taskAgentKey falls back to a key of
// the task itself. IndependentOf credits a check of a producer's work only when the producer's
// launch names an agent other than the check's, so a producer confirmed without one can never get
// an independent pass.
func (rig TaskWorkflowRig) ConfirmAuthor(t *testing.T, attempt, team string, worker TourCaller) string {
	t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm launch "+attempt+" as its author", rig.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, rig.Daemon, map[string]any{
		"team_run": team, "session": worker.Token, "agent_key": worker.Token, "binding_id": binding,
		"readiness_revision": rig.LaunchRevision(t, attempt),
	}), http.StatusOK)
	return binding
}
