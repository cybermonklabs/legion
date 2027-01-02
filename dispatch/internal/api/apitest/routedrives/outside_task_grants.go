//go:build testhooks

package routedrives

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func SeedOutsideTaskGrantRead(t *testing.T, broker *testserver.BrokerTokenRig) (apitest.RosterGrant, testserver.TourCaller) {
	t.Helper()
	tour := &testserver.RouteTour{Handler: broker.Handler, Database: broker.Database, BrokerTokens: broker.Broker}
	issue := tour.Issue(t)
	source := testserver.TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
	const repository = "acme/roster-audit"
	testserver.SetDefaultRepository(t, tour.Handler, core.LegionProjectOfForTest(issue.Key), repository)
	source.SetPlan(t, map[string]any{"id": apitest.ReadProbeTask, "role": "reviewer"})
	executor, team := testserver.ActiveTaskTeam(t, tour)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "seed an outside grant",
		source.Call(t, http.MethodPost, "/tasks/"+apitest.ReadProbeTask+"/take", executor.Daemon,
			apitest.OutsideTaskTakeBody(executor.Issue.Key, team, source.Revision(t, apitest.ReadProbeTask), repository, "reviewer")), http.StatusOK))
	return testserver.RosterGrantFromWorkflow(t, source, grant.Attempt, team, executor.Issue.Key), executor.Daemon
}
