//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TakeGeneratedRolesTask(t *testing.T, f TaskSettlementFixture, slot workflowstore.TaskSlot) string {
	t.Helper()
	response := apitest.WantStatus(t, "take "+slot.Key, f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take",
		f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), slot.ReadinessRevision)), http.StatusOK)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, response)
	if grant.TeamRun != f.Team || grant.Attempt == "" {
		t.Fatalf("take %s = %+v, want an attempt for %s", slot.Key, grant, f.Team)
	}
	return grant.Attempt
}
