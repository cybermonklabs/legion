package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestE7TakeInLeavesAnEligibleChildUnclaimed(t *testing.T) {
	t.Parallel()
	rig := newControllerAPIRig(t, testServerOptions{})
	project := brokerTestProject
	labels := []string{"legion"}
	original := rig.issue(t, project, "Original parent", map[string]any{"labels": labels}).Key
	receiving := rig.issue(t, project, "Receiving parent", map[string]any{"labels": labels}).Key
	child := rig.issue(t, project, "Waiting for admission", map[string]any{"labels": labels, "parent": original}).Key
	for _, parent := range []struct{ key, session string }{{original, "original-architect"}, {receiving, "receiving-architect"}} {
		rig.saySession(parent.session, project, parent.session)
		requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, "/api/v2/issues/"+parent.key, map[string]any{"status": "in_progress"}), http.StatusOK)
		seedExec(t, rig.database, "claim the parent", `update issues set mode='a2', claimed_by=jsonb_build_object('kind','session','id',$2::text), claimed_at=now() where key=$1`, parent.key, parent.session)
	}
	seedExec(t, rig.database, "set the child to A2", `update issues set mode='a2' where key=$1`, child)
	path := "/api/v2/issues/" + child
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"status": "todo"}), http.StatusOK)

	move := map[string]any{"parent": receiving}
	requireWorkEngineStatus(t, rig.send(t, "original-architect", http.MethodPatch, path, move), http.StatusForbidden)
	moved := rig.send(t, "receiving-architect", http.MethodPatch, path, move)
	requireWorkEngineStatus(t, moved, http.StatusOK)
	issue := decodeBody[model.Issue](t, moved)
	if issue.Parent == nil || *issue.Parent != receiving || issue.Status != "todo" || issue.Claim != nil {
		t.Fatalf("take-in must attach the waiting child without claiming or starting it: %s", moved.Body)
	}

	view := e7Issue(t, e7Snapshot(t, rig), child)
	if !view.Eligible {
		t.Fatalf("take-in made the waiting child ineligible: %+v", view)
	}

	blocker := rig.issue(t, project, "Unfinished dependency", nil).Key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	if view := e7Issue(t, e7Snapshot(t, rig), child); view.Eligible {
		t.Fatalf("the waiting child stayed eligible after adding an open blocker: %+v", view)
	}
}
