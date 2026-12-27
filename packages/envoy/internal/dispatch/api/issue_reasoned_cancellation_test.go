package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const cancellationReason = "The dependent still needs a delivery, but this child will not deliver it."

func TestManagingParentCancelsAnUnfinishedChild(t *testing.T) {
	t.Parallel()
	rig := childStatusRig(t)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	managing := rig.provenSession(t, childStatusArchitect)
	tour := &routeTour{handler: rig.handler, database: rig.database, served: rig.served, brokerTokens: rig.broker}

	newChild := func(t *testing.T) string {
		t.Helper()
		child := rig.issue(t, nil, parent, "triage")
		wantStatus(t, "the proven managing parent makes the child runnable", childStatusRoutes[1].write(t, rig, managing, child, "todo", false), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, child, "todo", parent)
		if closeEvents := tour.eventCount(t, child, "issue.closed"); closeEvents != 0 {
			t.Fatalf("fixture child %s already has %d close events", child, closeEvents)
		}
		return child
	}
	request := func(t *testing.T, child string) map[string]any {
		t.Helper()
		return map[string]any{"request_id": uuid.NewString(), "expected_revision": issueLastSeq(t, rig.database, child)}
	}
	closeAs := func(t *testing.T, caller legionCredential, child string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return caller.send(t, http.MethodPost, "/api/v2/issues/"+child+"/close", body)
	}
	unchanged := func(t *testing.T, child string, before []childStatusSnapshot) {
		t.Helper()
		requireChildStatusUnchanged(t, rig, before, parent, child)
		if count := tour.eventCount(t, child, "issue.closed"); count != 0 {
			t.Errorf("refusal left %d close events for %s, want none", count, child)
		}
	}
	open := func(t *testing.T, child string) bool {
		t.Helper()
		children, err := openChildren(t.Context(), rig.database.Pool, parent)
		if err != nil {
			t.Fatalf("read open children of %s: %v", parent, err)
		}
		return slices.ContainsFunc(children, func(row closeReasonDetail) bool { return row.Key == child })
	}

	child := newChild(t)
	if !t.Run("no_reason", func(t *testing.T) {
		before := childStatusSnapshotOf(t, rig, parent, child)
		// The established R35 guard refuses an ordinary close by the actual managing parent.
		legacy := childStatusRoutes[1].write(t, rig, managing, child, "done", false)
		requireChildStatusRefusal(t, legacy, "STATUS_WRITE_NOT_PERMITTED", "done")
		if t.Failed() {
			t.FailNow()
		}
		unchanged(t, child, before)

		without := request(t, child)
		// A proven daemon's no-reason close reaches verification and finds the actual missing delivery.
		daemon := rig.credential(t, legionDaemonToken)
		wantCloseRefused(t, closeAs(t, daemon, child, without), apicode.CloseDeliveryMissing, "default branch")
		unchanged(t, child, before)

		response := closeAs(t, managing, child, request(t, child))
		wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "default branch")
		unchanged(t, child, before)
		t.Logf("R35 direct close refused with %s. Verified close without a reason returned %d: %s", "STATUS_WRITE_NOT_PERMITTED", response.Code, response.Body.String())
	}) {
		t.Fatal("fixture/control stop before the reasoned close")
	}

	t.Run("wrong_parent", func(t *testing.T) {
		const wrongSession = "ses-cancellation-other-parent"
		other := rig.issue(t, []string{"legion"}, "", "in_progress")
		rig.publishRoles(t, other, architectOf(wrongSession))
		before := childStatusSnapshotOf(t, rig, parent, child)
		body := request(t, child)
		body["reason"] = cancellationReason
		response := closeAs(t, rig.provenSession(t, wrongSession), child, body)
		if response.Code != http.StatusForbidden {
			t.Errorf("unrelated architect's request returned %d: %s, want 403", response.Code, response.Body.String())
		}
		unchanged(t, child, before)
	})

	t.Run("replaced_parent", func(t *testing.T) {
		moved := newChild(t)
		replacement := rig.issue(t, []string{"legion"}, "", "in_progress")
		rig.publishRoles(t, replacement, architectOf("ses-cancellation-replacement"))
		wantStatus(t, "reparent the child as a person", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+moved,
			map[string]any{"parent": replacement}), http.StatusOK)
		(ruleRig{database: rig.database}).requireIssue(t, moved, "todo", replacement)
		before := childStatusSnapshotOf(t, rig, parent, moved, replacement)
		body := request(t, moved)
		body["reason"] = cancellationReason
		response := closeAs(t, managing, moved, body)
		if response.Code != http.StatusForbidden {
			t.Errorf("former parent's request at the current revision returned %d: %s, want 403", response.Code, response.Body.String())
		}
		requireChildStatusUnchanged(t, rig, before, parent, moved, replacement)
	})

	t.Run("worker_with_custody", func(t *testing.T) {
		target := newChild(t)
		actor := "ses-cancellation-custody-worker"
		worker := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: target}, daemon: outageByItsDaemon(t, tour, brokerTestProject, nil).As}
		worker.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
		team := uuid.NewString()
		attempt := worker.take(t, "work", team)
		session := worker.worker(t, actor)
		worker.confirm(t, attempt, team, session)
		before := childStatusSnapshotOf(t, rig, parent, target)
		body := request(t, target)
		body["reason"] = cancellationReason
		response := worker.call(t, http.MethodPost, "/close", session, body)
		if response.Code != http.StatusForbidden {
			t.Errorf("worker's request with active custody returned %d: %s, want 403", response.Code, response.Body.String())
		}
		unchanged(t, target, before)
	})

	t.Run("unfinished", func(t *testing.T) {
		if !open(t, child) {
			t.Fatalf("open-child check cannot see fixture child %s before the request", child)
		}
		body := request(t, child)
		body["reason"] = cancellationReason
		response := closeAs(t, managing, child, body)
		row := readMarkedIssueState(t, rig.database, child)
		requestID := body["request_id"].(string)
		recorded, found, err := readCloseRecord(t.Context(), rig.database.Pool, child, requestID)
		if err != nil {
			t.Fatalf("read the persisted cancellation request: %v", err)
		}
		var marks int
		var disposition, reason, actorKind, actor, eventRequest string
		var foldedInto bool
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*), coalesce(max(payload #>> '{close,disposition}'), ''),
			coalesce(max(payload #>> '{close,reason}'), ''), coalesce(max(payload #>> '{close,actor,kind}'), ''),
			coalesce(max(payload #>> '{close,actor,id}'), ''), coalesce(max(payload #>> '{close,request_id}'), ''),
			coalesce(bool_or((payload->'close') ? 'folded_into'), false)
			from events where issue_key = $1 and type = 'issue.closed'`, child).
			Scan(&marks, &disposition, &reason, &actorKind, &actor, &eventRequest, &foldedInto); err != nil {
			t.Fatalf("read the child's stored close event: %v", err)
		}
		t.Logf("reason-bearing POST returned %d: %s", response.Code, response.Body.String())
		if row.status != "done" {
			t.Errorf("stored child status = %q, want done", row.status)
		}
		if marks != 1 || disposition != "cancelled" {
			t.Errorf("stored issue.closed count = %d, disposition = %q, want one cancelled close", marks, disposition)
		}
		if !found || recorded.Outcome != closeOutcomeClosed || recorded.Reason != cancellationReason ||
			recorded.Actor.Kind != "session" || recorded.Actor.ID != childStatusArchitect {
			t.Errorf("stored close found=%t record=%+v, want closed with reason %q by session %q",
				found, recorded, cancellationReason, childStatusArchitect)
		}
		if eventRequest != requestID || reason != cancellationReason || actorKind != "session" || actor != childStatusArchitect || foldedInto {
			t.Errorf("stored event request=%q reason=%q actor=%s/%q folded_into present=%t, want request %q reason %q and the managing session with no fold target",
				eventRequest, reason, actorKind, actor, foldedInto, requestID, cancellationReason)
		}
		if open(t, child) {
			t.Errorf("parent's open-child check still counts %s", child)
		}
		if t.Failed() {
			return
		}
		wantClosed(t, response, closeOutcomeClosed)
		before := childStatusSnapshotOf(t, rig, parent, child)
		retry := closeAs(t, managing, child, body)
		if !sameCloseRecord(retry, response) {
			t.Errorf("retry returned %d %s, want original %d %s", retry.Code, retry.Body.String(), response.Code, response.Body.String())
		}
		requireChildStatusUnchanged(t, rig, before, parent, child)
		changed := withFields(body, map[string]any{"reason": "This is a different explanation."})
		wantCloseError(t, closeAs(t, managing, child, changed), apicode.CloseRequestReused)
		requireChildStatusUnchanged(t, rig, before, parent, child)
		after, found, err := readCloseRecord(t.Context(), rig.database.Pool, child, requestID)
		if err != nil || !found || after.Reason != recorded.Reason || after.Actor != recorded.Actor || !after.AnsweredAt.Equal(recorded.AnsweredAt) {
			t.Errorf("retry changed the stored receipt from %+v to %+v (found=%t err=%v)", recorded, after, found, err)
		}
		assertNoCancellationCredit(t, rig, child)
	})

	t.Run("verified_close_of_complete_work", func(t *testing.T) {
		complete := newCloseRig(t, "CCMP")
		complete.protectedMerge(t, 70)
		wantClosed(t, complete.close(t, complete.daemon, uuid.NewString(), complete.revision(t)), closeOutcomeClosed)
		if status, mark := complete.status(t), complete.closedMark(t); status != "done" || mark == nil || mark.Disposition != "verified" {
			t.Errorf("complete issue status=%s close=%+v, want done with a verified close", status, mark)
		}
	})
}

func assertNoCancellationCredit(t *testing.T, rig *legionStatusRig, child string) {
	t.Helper()
	var passes int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_results where issue_key = $1 and verdict = 'pass'`, child).Scan(&passes); err != nil {
		t.Fatalf("read stored passes on %s: %v", child, err)
	}
	if passes != 0 {
		t.Errorf("cancellation recorded %d passes on %s, want none", passes, child)
	}
	view, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, child)
	if err != nil {
		t.Fatalf("read stored delivery on %s: %v", child, err)
	}
	for _, pull := range view.PullRequestsForClose() {
		if merge := pull.DeliveryMerge(); merge != "" {
			t.Errorf("cancellation gave %s protected delivery %s", child, merge)
		}
	}
	for _, attempt := range view.Attempts {
		if attempt.Delivered {
			t.Errorf("cancellation credited delivery to %s attempt %s", child, attempt.ID)
		}
	}
}
