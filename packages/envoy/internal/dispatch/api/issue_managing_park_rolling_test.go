package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestManagingParentRefusesResumeAcrossAnUnmarkedOldStop(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, testServerOptions{})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	architect := rig.provenSession(t, childStatusArchitect)
	patch := childStatusRoutes[1]
	for _, name := range []string{"old stop with title edit", "new title edit only"} {
		t.Run(name, func(t *testing.T) {
			child := rig.issue(t, nil, parent, "in_progress")
			requireTaken(t, "the parent parks the child", patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
			seedExec(t, rig.database, "keep the managing-parent grant in the red control", `update events
				set payload = jsonb_set(payload, '{status_role}', '"managing_parent"')
				where issue_key = $1 and type = 'issue.updated' and payload->'changed' @> '["status"]'
				and payload->>'status' = 'backlog'`, child)
			fields := map[string]any{"title": "Edited while parked"}
			if name == "old stop with title edit" {
				fields["status"] = "backlog"
			}
			requireTaken(t, "the person updates the parked child", rig.asPerson(t, http.MethodPatch,
				"/api/v1/issues/"+child, fields), http.StatusOK)
			if name == "old stop with title edit" {
				seedExec(t, rig.database, "the payload an older Dispatch replica records", `update events
					set payload = payload - 'status_rights' - 'status_role'
					where issue_key = $1 and seq = $2 and type = 'issue.updated' and payload->'changed' = '["title"]'`,
					child, issueLastSeq(t, rig.database, child))
			}
			var changed, status, actorKind string
			var rights *bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select (payload->'changed')::text, payload->>'status',
				actor->>'kind', (payload->>'status_rights')::boolean from events
				where issue_key = $1 and type = 'issue.updated' order by seq desc limit 1`, child).
				Scan(&changed, &status, &actorKind, &rights); err != nil || changed != `["title"]` || status != "backlog" || actorKind != "user" {
				t.Fatalf("the parked update must look like a person's title edit, got %q %q %q: %v", changed, status, actorKind, err)
			}
			before := childStatusSnapshotOf(t, rig, child)
			response := patch.write(t, rig, architect, child, "todo", false)
			if name == "old stop with title edit" {
				if rights != nil {
					t.Fatal("the older replica's update must have no status-rights fact")
				}
				requireChildStatusRefusal(t, response, "STATUS_WRITE_NOT_PERMITTED", "cannot verify the last stop")
				requireChildStatusUnchanged(t, rig, before, child)
				return
			}
			if rights == nil || *rights {
				t.Fatal("a new title-only edit on the parked child must record status_rights false")
			}
			requireTaken(t, "a known title-only edit does not cancel the park", response, http.StatusOK)
		})
	}
}

func TestManagingParentResumeRequiresTheChildsDependenciesToBeDone(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, testServerOptions{})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	architect := rig.provenSession(t, childStatusArchitect)
	child := rig.issue(t, nil, parent, "in_progress")
	blocker := rig.issue(t, nil, "", "todo")
	patch := childStatusRoutes[1]
	requireTaken(t, "the parent parks the child", patch.write(t, rig, architect, child, "backlog", false), http.StatusOK)
	requireTaken(t, "the person records a dependency", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child,
		map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	before := childStatusSnapshotOf(t, rig, child)
	requireChildStatusRefusal(t, patch.write(t, rig, architect, child, "todo", false), "STATUS_WRITE_NOT_PERMITTED", "open dependency")
	requireChildStatusUnchanged(t, rig, before, child)
	setChildStatusAsPerson(t, rig, blocker, "done")
	requireTaken(t, "the parent resumes the eligible child", patch.write(t, rig, architect, child, "todo", false), http.StatusOK)
}

func TestManagingParentCannotResumeItsEarlierControllerStop(t *testing.T) {
	t.Parallel()
	rig := provenSessionsRigOn(t, testServerOptions{})
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusController))
	child := rig.issue(t, nil, parent, "in_progress")
	caller := rig.provenSession(t, childStatusController)
	park := childStatusRoutes[0]
	requireTaken(t, "the caller with both permissions stops the child", park.write(t, rig, caller, child, "backlog", false), http.StatusOK)
	otherParent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, otherParent, architectOf(childStatusArchitect))
	controllerStopped := rig.issue(t, nil, otherParent, "in_progress")
	requireTaken(t, "the controller alone stops this child", park.write(t, rig, caller, controllerStopped, "backlog", false), http.StatusOK)
	requireTaken(t, "the caller loses its controller permission", rig.credential(t, legionDaemonToken).send(t, http.MethodPut,
		controllerAPIPath(brokerTestProject), map[string]any{"session": nil, "status_session": nil, "revision": 2}), http.StatusOK)
	before := childStatusSnapshotOf(t, rig, child, controllerStopped)
	resume := childStatusRoutes[1]
	dual := resume.write(t, rig, caller, child, "todo", false)
	control := resume.write(t, rig, rig.provenSession(t, childStatusArchitect), controllerStopped, "todo", false)
	for _, answer := range []*httptest.ResponseRecorder{dual, control} {
		requireChildStatusRefusal(t, answer, "STATUS_WRITE_NOT_PERMITTED", "controller stopped")
	}
	dualText := decodeBody[refusalAnswer](t, dual).Error
	controlText := decodeBody[refusalAnswer](t, control).Error
	t.Logf("earlier controller-permission stop: %s", dualText)
	t.Logf("controller-only stop: %s", controlText)
	dualReason := strings.TrimPrefix(dualText, child)
	controlReason := strings.TrimPrefix(controlText, controllerStopped)
	if dualReason != controlReason {
		t.Fatalf("two controller stops returned different refusals: %q and %q", dualReason, controlReason)
	}
	requireChildStatusUnchanged(t, rig, before, child, controllerStopped)
}
