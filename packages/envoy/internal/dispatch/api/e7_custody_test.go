package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/engineevent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestE7TakeInLeavesAnEligibleChildUnclaimedAndMovesItsOverdueWork(t *testing.T) {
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

	now := time.Now().UTC()
	post := func(view engineevent.EngineSnapshotIssue) *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, "daemon-"+project, http.MethodPost, path+"/obligations", map[string]any{
			"request_id": uuid.NewString(), "run_epoch": view.RunEpoch, "mode_epoch": view.ModeEpoch,
			"expected_revision": view.Revision, "authority_epoch": nil, "kind": "overdue_child", "subject_issue": nil,
			"source_id":  fmt.Sprintf("%s:%d:%d", child, view.RunEpoch, view.EligibilityRevision),
			"owed_since": now.Add(-time.Hour).Format(time.RFC3339Nano), "deadline": now.Format(time.RFC3339Nano),
		})
	}
	view := e7Issue(t, e7Snapshot(t, rig), child)
	if !view.Eligible {
		t.Fatalf("take-in made the waiting child ineligible: %+v", view)
	}
	opened := post(view)
	requireWorkEngineStatus(t, opened, http.StatusOK)
	answer := decodeBody[engineevent.EngineHTTPAnswer](t, opened)
	var obligation engineevent.EngineRequestObligationResult
	if err := json.Unmarshal(answer.Result, &obligation); answer.Answer != "committed" || err != nil || obligation.AddressedIssue != receiving {
		t.Fatalf("overdue work must go to the receiving parent: %s (%v)", opened.Body, err)
	}

	blocker := rig.issue(t, project, "Unfinished dependency", nil).Key
	requireWorkEngineStatus(t, rig.asPerson(t, http.MethodPatch, path, map[string]any{"blocked_by": []string{blocker}}), http.StatusOK)
	current := e7Snapshot(t, rig)
	dispose := workLedgerBody(e7Issue(t, current, receiving).Revision)
	dispose["obligation_ids"] = []string{obligation.ObligationID}
	decided := rig.send(t, "receiving-architect", http.MethodPost, "/api/v2/issues/"+receiving+"/work-record/decisions", dispose)
	requireWorkEngineStatus(t, decided, http.StatusOK)
	if answer := decodeBody[engineevent.EngineHTTPAnswer](t, decided); answer.Answer != "cancelled" || answer.Reason == nil || *answer.Reason != "premise_stale" {
		t.Fatalf("the receiving architect must not dispose of work for a child that stopped being eligible: %s", decided.Body)
	}
	refused := post(e7Issue(t, e7Snapshot(t, rig), child))
	requireWorkEngineStatus(t, refused, http.StatusOK)
	if answer := decodeBody[engineevent.EngineHTTPAnswer](t, refused); answer.Answer != "cancelled" || answer.Reason == nil || *answer.Reason != "premise_stale" {
		t.Fatalf("an ineligible child must not open overdue work even with its current revision: %s", refused.Body)
	}
}
