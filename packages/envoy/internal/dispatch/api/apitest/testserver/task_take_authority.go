//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	daemon := rig.Daemon
	apitest.WantStatus(t, "start the team's own issue", rig.Call(t, http.MethodPatch, "", TourPerson("alice"), map[string]any{
		"labels_add": []string{"legion"}, "status": "in_progress",
	}), http.StatusOK)
	apitest.WantStatus(t, "publish the team's current architect", rig.Call(t, http.MethodPut, "/role-holder-session-set", daemon, map[string]any{
		"holders": []map[string]any{{"role": "architect", "session": "session-architect"}},
	}), http.StatusOK)
	state := apitest.DecodeBody[api.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the owning team's plan task",
		rig.Call(t, http.MethodGet, "/workflow", TourPerson("alice"), nil), http.StatusOK))
	if state.PlanCustody == nil || !state.PlanCustody.Ready {
		t.Fatalf("the active team's plan is missing or unready: %+v", state.PlanCustody)
	}
	team := uuid.NewString()
	apitest.WantStatus(t, "bind the team's run to its own plan task", rig.Call(t, http.MethodPost, "/tasks/@plan/take", daemon,
		apitest.TakeTaskBody(team, uuid.NewString(), state.PlanCustody.ReadinessRevision)), http.StatusOK)
	return team
}
