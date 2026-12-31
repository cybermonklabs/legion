//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func RosterGrantFromWorkflow(t *testing.T, source TaskWorkflowRig, attempt, teamRun, teamIssue string) apitest.RosterGrant {
	t.Helper()
	selected := ReadDependencyWorkflow(t, source)
	for _, slot := range selected.Tasks {
		if attempt != "" && slot.Attempt == attempt && slot.Key != "" {
			return apitest.RosterGrant{Issue: source.Issue.Key, Task: slot.Key, Attempt: attempt, TeamRun: teamRun,
				TeamIssue: teamIssue, Revision: selected.Revision}
		}
	}
	t.Fatalf("grant %s is missing from the original workflow: %+v", attempt, selected.Tasks)
	return apitest.RosterGrant{}
}

func SeedOutsideTaskGrantRead(t *testing.T, broker *BrokerTokenRig) (apitest.RosterGrant, TourCaller) {
	t.Helper()
	tour := &RouteTour{Handler: broker.Handler, Database: broker.Database, BrokerTokens: broker.Broker}
	issue := tour.Issue(t)
	source := TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As}
	const repository = "acme/roster-audit"
	SetDefaultRepository(t, tour.Handler, core.LegionProjectOfForTest(issue.Key), repository)
	source.SetPlan(t, map[string]any{"id": apitest.ReadProbeTask, "role": "reviewer"})
	executor, team := ActiveTaskTeam(t, tour)
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "seed an outside grant",
		source.Call(t, http.MethodPost, "/tasks/"+apitest.ReadProbeTask+"/take", executor.Daemon,
			apitest.OutsideTaskTakeBody(executor.Issue.Key, team, source.Revision(t, apitest.ReadProbeTask), repository, "reviewer")), http.StatusOK))
	return RosterGrantFromWorkflow(t, source, grant.Attempt, team, executor.Issue.Key), executor.Daemon
}
