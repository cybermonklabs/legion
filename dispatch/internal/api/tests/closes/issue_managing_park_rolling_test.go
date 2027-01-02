//go:build testhooks

package closes_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestatetest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

func TestManagingParentRefusesResumeAcrossAnUnmarkedOldStop(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	patch := issuestatetest.ChildStatusRoutes[1]
	for _, name := range []string{"old stop with title edit", "new title edit only"} {
		t.Run(name, func(t *testing.T) {
			child := rig.Issue(t, nil, parent, "in_progress")
			apitest.RequireTaken(t, "the parent parks the child", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
			apitest.SeedExec(t, rig.Database, "keep the managing-parent grant in the red control", `update events
				set payload = jsonb_set(payload, '{status_role}', '"managing_parent"')
				where issue_key = $1 and type = 'issue.updated' and payload->'changed' @> '["status"]'
				and payload->>'status' = 'backlog'`, child)
			fields := map[string]any{"title": "Edited while parked"}
			if name == "old stop with title edit" {
				fields["status"] = "backlog"
			}
			apitest.RequireTaken(t, "the person updates the parked child", rig.AsPerson(t, http.MethodPatch,
				"/api/v1/issues/"+child, fields), http.StatusOK)
			if name == "old stop with title edit" {
				apitest.SeedExec(t, rig.Database, "the payload an older Dispatch replica records", `update events
					set payload = payload - 'status_rights' - 'status_role'
					where issue_key = $1 and seq = $2 and type = 'issue.updated' and payload->'changed' = '["title"]'`,
					child, apitest.IssueLastSeq(t, rig.Database, child))
			}
			var changed, status, actorKind string
			var rights *bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select (payload->'changed')::text, payload->>'status',
				actor->>'kind', (payload->>'status_rights')::boolean from events
				where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).
				Scan(&changed, &status, &actorKind, &rights); err != nil || changed != `["title"]` || status != "backlog" || actorKind != "user" {
				t.Fatalf("the parked update must look like a person's title edit, got %q %q %q: %v", changed, status, actorKind, err)
			}
			before := issuestatetest.ChildStatusSnapshotOf(t, rig, child)
			response := patch.Write(t, rig, architect, child, "todo", false)
			if name == "old stop with title edit" {
				if rights != nil {
					t.Fatal("the older replica's update must have no status-rights fact")
				}
				issuestatetest.RequireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "cannot verify the last stop")
				issuestatetest.RequireChildStatusUnchanged(t, rig, before, child)
				return
			}
			if rights == nil || *rights {
				t.Fatal("a new title-only edit on the parked child must record status_rights false")
			}
			apitest.RequireTaken(t, "a known title-only edit does not cancel the park", response, http.StatusOK)
		})
	}
}

func TestManagingParentResumeRequiresTheChildsDependenciesToBeDone(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	architect := rig.ProvenSession(t, apitest.ChildStatusArchitect)
	child := rig.Issue(t, nil, parent, "in_progress")
	blocker := rig.Issue(t, nil, "", "todo")
	patch := issuestatetest.ChildStatusRoutes[1]
	apitest.RequireTaken(t, "the parent parks the child", patch.Write(t, rig, architect, child, "backlog", false), http.StatusOK)
	apitest.RequireTaken(t, "the person records a dependency", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
		map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, child)
	issuestatetest.RequireChildStatusRefusal(t, patch.Write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "open dependency")
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, child)
	testserver.SetChildStatusAsPerson(t, rig, blocker, "done")
	apitest.RequireTaken(t, "the parent resumes the eligible child", patch.Write(t, rig, architect, child, "todo", false), http.StatusOK)
}

func TestManagingParentCannotResumeItsEarlierControllerStop(t *testing.T) {
	t.Parallel()
	rig := testserver.ProvenSessionsRigOn(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusController))
	child := rig.Issue(t, nil, parent, "in_progress")
	caller := rig.ProvenSession(t, apitest.ChildStatusController)
	park := issuestatetest.ChildStatusRoutes[0]
	apitest.RequireTaken(t, "the caller with both permissions stops the child", park.Write(t, rig, caller, child, "backlog", false), http.StatusOK)
	otherParent := rig.Issue(t, []string{"legion"}, "", "in_progress")
	rig.PublishRoles(t, otherParent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
	controllerStopped := rig.Issue(t, nil, otherParent, "in_progress")
	apitest.RequireTaken(t, "the controller alone stops this child", park.Write(t, rig, caller, controllerStopped, "backlog", false), http.StatusOK)
	apitest.RequireTaken(t, "the caller loses its controller permission", rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPut,
		apitest.ControllerAPIPath(apitest.BrokerTestProject), map[string]any{"session": nil, "status_session": nil, "revision": 2}), http.StatusOK)
	before := issuestatetest.ChildStatusSnapshotOf(t, rig, child, controllerStopped)
	resume := issuestatetest.ChildStatusRoutes[1]
	dual := resume.Write(t, rig, caller, child, "todo", false)
	control := resume.Write(t, rig, rig.ProvenSession(t, apitest.ChildStatusArchitect), controllerStopped, "todo", false)
	for _, answer := range []*httptest.ResponseRecorder{dual, control} {
		issuestatetest.RequireChildStatusRefusal(t, answer, "STATUS_WRITE_NOT_PERMITTED", "controller stopped")
	}
	dualText := apitest.DecodeBody[apitest.RefusalAnswer](t, dual).Error
	controlText := apitest.DecodeBody[apitest.RefusalAnswer](t, control).Error
	t.Logf("earlier controller-permission stop: %s", dualText)
	t.Logf("controller-only stop: %s", controlText)
	dualReason := strings.TrimPrefix(dualText, child)
	controlReason := strings.TrimPrefix(controlText, controllerStopped)
	if dualReason != controlReason {
		t.Fatalf("two controller stops returned different refusals: %q and %q", dualReason, controlReason)
	}
	issuestatetest.RequireChildStatusUnchanged(t, rig, before, child, controllerStopped)
}
