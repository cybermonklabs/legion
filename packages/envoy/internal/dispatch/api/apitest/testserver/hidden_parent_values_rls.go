//go:build testhooks

package testserver

import (
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func NewWorldBelowAnotherProject(t *testing.T) *DriveWorld {
	t.Helper()
	world := NewDriveWorld(t)
	handler := world.Rig.Handler
	apitest.CreateTestProject(t, handler, apitest.HiddenAncestorsProject)
	create := func(project, title string, more map[string]any) string {
		body := map[string]any{"project": project, "title": title, "force": true}
		maps.Copy(body, more)
		return apitest.CreateAdvancingIssue(t, handler, body, "alice").Key
	}
	top := create(apitest.HiddenAncestorsProject, "Amber bridge above", map[string]any{"priority": 1, "advances": []string{world.Values["priority"]}})
	parent := create(apitest.HiddenAncestorsProject, "Violet harbor between", map[string]any{"parent": top})
	boarded := create(apitest.DriveProject, "Quartz lantern boarded", nil)
	apitest.CreateTestPriority(t, handler, map[string]any{"id": "parked-goal", "title": "The parked issue's own goal"}, "alice")
	parked := create(apitest.DriveProject, apitest.ParkedBelowTheHidden, map[string]any{"advances": []string{"parked-goal"}})
	apitest.MoveTestIssue(t, handler, parked, "backlog", "alice")
	apitest.SeedExec(t, world.Raw, "give every visible root the hidden parent", `update issues set parent_key = $1 where parent_key is null and project_key <> $2`, parent, apitest.HiddenAncestorsProject)
	apitest.SeedExec(t, world.Raw, "leave no visible issue a priority of its own", `update issues set priority = null where project_key <> $1`, apitest.HiddenAncestorsProject)
	now := time.Now().UTC()
	apitest.SeedLegionObservation(t, world.Raw, apitest.DriveProject, boarded, legion.FieldPhase, `"`+legion.PhaseImplementing+`"`, now.Add(-time.Hour))
	apitest.SeedLegionRead(t, world.Raw, apitest.DriveProject, now, "")
	architecture := apitest.DecodeBody[model.ArchitectureTree](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+apitest.DriveProject+"/architecture", nil, "alice"))
	if len(architecture.Components) == 0 {
		t.Fatal("the seeded project has no component to attach an issue to")
	}
	apitest.RequireTaken(t, "attach a component", apitest.PatchComponents(t, handler, boarded, map[string]any{"mode": "explicit", "ids": []string{architecture.Components[0].ID}}), http.StatusOK)
	return world
}
