//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
)

func ActiveTaskTeam(t *testing.T, tour *RouteTour) (TaskWorkflowRig, string) {
	t.Helper()
	issue := tour.Issue(t)
	daemon := OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
	rig := TaskWorkflowRig{RouteTour: tour, Issue: issue, Daemon: daemon}
	return rig, ActivateTaskTeam(t, rig)
}

func ActivateTaskTeam(t *testing.T, rig TaskWorkflowRig) string {
	t.Helper()
	team := uuid.NewString()
	ActivateTaskTeamRun(t, rig, team)
	return team
}

func ActivateTaskTeamIssue(t *testing.T, rig TaskWorkflowRig) {
	t.Helper()
	apitest.WantStatus(t, "start the team's own issue", rig.Call(t, http.MethodPatch, "", TourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
	apitest.WantStatus(t, "publish the team's current architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", rig.Daemon, map[string]any{
		"holders": []map[string]any{{"role": "architect", "session": "session-architect"}},
	}), http.StatusOK)
}

func ActivateTaskTeamRun(t *testing.T, rig TaskWorkflowRig, team string) {
	t.Helper()
	ActivateTaskTeamIssue(t, rig)
	state := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the owning team's plan task",
		rig.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK))
	if state.PlanCustody == nil || !state.PlanCustody.Ready {
		t.Fatalf("the active team's plan is missing or unready: %+v", state.PlanCustody)
	}
	apitest.WantStatus(t, "bind the team's run to its own plan task", rig.Call(t, http.MethodPost, "/tasks/@plan/take", rig.Daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), state.PlanCustody.ReadinessRevision)), http.StatusOK)
}
