//go:build testhooks

package issuestest

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TakeNativeStepFromPrivateTeam(t *testing.T, source testserver.TaskWorkflowRig) (taker testserver.TaskWorkflowRig, team, attempt string) {
	t.Helper()
	source.SetPlan(t, apitest.GraphTask("work"))
	testserver.SetDefaultRepository(t, source.Handler, core.LegionProjectOfForTest(source.Issue.Key), "acme/source")
	taker, team = testserver.ActiveTaskTeam(t, source.RouteTour)
	takerProject := core.LegionProjectOfForTest(taker.Issue.Key)
	apitest.SeedExec(t, source.Database, "make the executing project private", `update projects set visibility = 'private' where key = $1`, takerProject)
	const architect = "native-private-team-architect"
	apitest.WantStatus(t, "record the taking team's architect", taker.Call(t, http.MethodPut,
		"/role-holder-session-set", taker.Daemon, map[string]any{
			"holders": []map[string]any{{"role": "architect", "session": architect}},
		}), http.StatusOK)
	take := apitest.OutsideTaskTakeBody(taker.Issue.Key, team, source.Revision(t, "work"), "acme/source", "implementer")
	take["architect_session"] = architect
	grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the source task from the private team", source.Call(t, http.MethodPost, "/tasks/work/take", taker.Daemon, take), http.StatusOK))
	return taker, team, grant.Attempt
}
