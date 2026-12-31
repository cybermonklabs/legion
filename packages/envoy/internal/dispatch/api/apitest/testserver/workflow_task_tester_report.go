//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func (f TaskSettlementFixture) ConfirmRevision(t *testing.T, attempt string, worker TourCaller, head string) string {
	t.Helper()
	binding := uuid.NewString()
	apitest.WantStatus(t, "confirm the task with a revision and no pull request",
		f.Call(t, http.MethodPut, "/runs/"+attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
			TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
			Repository: apitest.SettlementRepo, Revision: head, ReadinessRevision: f.LaunchRevision(t, attempt),
		}), http.StatusOK)
	return binding
}
