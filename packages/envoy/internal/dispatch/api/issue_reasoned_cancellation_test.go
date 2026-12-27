package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const cancellationReason = "The dependent still needs a delivery, but this child will not deliver it."

// cancelledChildPull is the open, unmerged pull request the unfinished child holds when it is cancelled.
const cancelledChildPull = 4401

func TestManagingParentCancelsAnUnfinishedChild(t *testing.T) {
	t.Parallel()
	// The capacity-notice driver reads a failure before a subtest's product phase as a fixture stop.
	t.Log("CAPACITY_NOTICE_FIXTURE managing-parent-cancellation")
	rig := childStatusRig(t)
	parent := rig.issue(t, []string{"legion"}, "", "in_progress")
	rig.publishRoles(t, parent, architectOf(childStatusArchitect))
	managing := rig.provenSession(t, childStatusArchitect)
	tour := &routeTour{handler: rig.handler, database: rig.database, served: rig.served, brokerTokens: rig.broker}
	// One daemon credential for the whole test: the broker binds the project's daemon token to the
	// first caller's key, so a second credential for the same project is refused with
	// BROKER_TOKEN_KEY_MISMATCH.
	daemonCaller := outageByItsDaemon(t, tour, brokerTestProject, nil).As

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
	openChildKeys := func(t *testing.T, claim string) []string {
		t.Helper()
		children, err := openChildren(t.Context(), rig.database.Pool, parent)
		if err != nil {
			t.Fatalf("read open children of %s: %v", parent, err)
		}
		keys := make([]string, 0, len(children))
		for _, row := range children {
			keys = append(keys, row.Key)
		}
		t.Logf("CAPACITY_NOTICE_SUBJECT claim=%s size=%d parent=%s children=%v", claim, len(keys), parent, keys)
		if len(keys) == 0 {
			t.Fatalf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=%s parent=%s", claim, parent)
		}
		return keys
	}

	child := newChild(t)
	if !t.Run("no_reason", func(t *testing.T) {
		t.Log("CAPACITY_NOTICE_PRODUCT_PHASE reasonless-close-refused")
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
		t.Log("CAPACITY_NOTICE_PRODUCT_PHASE unrelated-architect-refused")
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
		t.Log("CAPACITY_NOTICE_PRODUCT_PHASE past-parent-refused")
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
		worker := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: target}, daemon: daemonCaller}
		worker.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
		team := uuid.NewString()
		attempt := worker.take(t, "work", team)
		session := worker.worker(t, actor)
		worker.confirm(t, attempt, team, session)
		t.Log("CAPACITY_NOTICE_PRODUCT_PHASE worker-with-custody-refused")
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
		// A sibling stays open, so the open-child check after the close still reads a non-empty population.
		sibling := newChild(t)
		// The child gets a real attempt and an open, unmerged pull request. The no-credit check after the
		// close then reads at least one attempt and one pull request.
		subject := taskWorkflowRig{routeTour: tour, issue: tourIssue{Key: child}, daemon: daemonCaller}
		subject.setPlan(t, map[string]any{"id": "work", "role": "implementer"})
		subjectAttempt := subject.take(t, "work", uuid.NewString())
		writeHeadOnBase(t, rig.database, closeRepo, cancelledChildPull, headCommit, "open", child, "main")
		// A task-form workflow reads a pull as a subject when the issue's task binds it, or when the
		// head row is attributed to the issue. Seed both, so the no-credit read has a real subject.
		bindTaskPull(t, rig.database, closeRepo, cancelledChildPull, child, "work")
		if openBefore := openChildKeys(t, "open-children-before"); !slices.Contains(openBefore, child) || !slices.Contains(openBefore, sibling) {
			t.Fatalf("CAPACITY_NOTICE_INCOMPLETE open-child check cannot see fixture children %s and %s before the request: %v", child, sibling, openBefore)
		}
		t.Log("CAPACITY_NOTICE_PRODUCT_PHASE reasoned-cancellation")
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
		openAfter := openChildKeys(t, "open-children-after")
		if slices.Contains(openAfter, child) {
			t.Errorf("parent's open-child check still counts %s", child)
		}
		if !slices.Contains(openAfter, sibling) {
			t.Errorf("parent's open-child check no longer counts the open sibling %s: %v", sibling, openAfter)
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
		credit := assertNoCancellationCredit(t, rig.database, child)
		if !slices.ContainsFunc(credit.attempts, func(attempt workflowstore.TaskAttempt) bool { return attempt.ID == subjectAttempt }) {
			t.Errorf("CAPACITY_NOTICE_INCOMPLETE subject-not-read the no-credit check did not read the cancelled child's attempt %s: %+v", subjectAttempt, credit.attempts)
		}
		if !slices.ContainsFunc(credit.pulls, func(pull workflowstore.TaskPull) bool {
			return pull.Repository == closeRepo && pull.Number == cancelledChildPull && pull.State == "open"
		}) {
			t.Errorf("CAPACITY_NOTICE_INCOMPLETE subject-not-read the no-credit check did not read the cancelled child's open pull request %s#%d: %+v", closeRepo, cancelledChildPull, credit.pulls)
		}
	})

	t.Run("verified_close_of_complete_work", func(t *testing.T) {
		complete := newCloseRig(t, "CCMP")
		// Positive counterpart: verified, delivered work shows credit on the surfaces the no-credit check reads.
		complete.approveVerification(t, checkStatesBlock("k1", ciCheckOrdinary, "The command exits successfully."))
		plan := map[string]any{"tasks": []any{closeTask("work", map[string]any{"merges": true})}}
		wantStatus(t, "register the complete issue's task plan", complete.putPlan(t, uuid.NewString(), plan), http.StatusOK)
		delivered := uuid.NewString()
		complete.seedAttempt(t, "work", delivered, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":70}`, closeRepo))
		complete.protectedMerge(t, 70)
		complete.record(t, "k1", "pass", headCommit)
		complete.passStands(t, "k1", model.PassStandsYes)
		t.Log("CAPACITY_NOTICE_PRODUCT_PHASE verified-close-of-complete-work")
		wantClosed(t, complete.close(t, complete.daemon, uuid.NewString(), complete.revision(t)), closeOutcomeClosed)
		if status, mark := complete.status(t), complete.closedMark(t); status != "done" || mark == nil || mark.Disposition != "verified" {
			t.Errorf("complete issue status=%s close=%+v, want done with a verified close", status, mark)
		}
		requireCancellationCreditVisible(t, complete.database, complete.issue, delivered)
	})
}

// cancellationCredit is what the no-credit check reads for one issue: the issue rows the pass count
// covers, the stored passes, the pull requests a close considers and the task attempts.
type cancellationCredit struct {
	issues   int
	passes   int
	pulls    []workflowstore.TaskPull
	attempts []workflowstore.TaskAttempt
}

func readCancellationCredit(t *testing.T, database *store.Store, issue string) cancellationCredit {
	t.Helper()
	var credit cancellationCredit
	if err := database.Pool.QueryRow(t.Context(), `select count(distinct i.key), count(r.id) filter (where r.verdict = 'pass')
		from issues i left join check_results r on r.issue_key = i.key or r.check_issue_key = i.key
		where i.key = $1`, issue).Scan(&credit.issues, &credit.passes); err != nil {
		t.Fatalf("read stored passes on %s: %v", issue, err)
	}
	view, err := workflowstore.ReadTaskWorkflow(t.Context(), database.Pool, issue)
	if err != nil {
		t.Fatalf("read stored delivery on %s: %v", issue, err)
	}
	credit.pulls, credit.attempts = view.PullRequestsForClose(), view.Attempts
	return credit
}

func assertNoCancellationCredit(t *testing.T, database *store.Store, child string) cancellationCredit {
	t.Helper()
	credit := readCancellationCredit(t, database, child)
	for _, subject := range []struct {
		claim string
		size  int
	}{
		{"cancelled-child-pass-count", credit.issues},
		{"cancelled-child-close-pulls", len(credit.pulls)},
		{"cancelled-child-attempts", len(credit.attempts)},
	} {
		t.Logf("CAPACITY_NOTICE_SUBJECT claim=%s size=%d issue=%s", subject.claim, subject.size, child)
		if subject.size == 0 {
			t.Errorf("CAPACITY_NOTICE_INCOMPLETE empty-subject claim=%s issue=%s", subject.claim, child)
		}
	}
	if credit.passes != 0 {
		t.Errorf("cancellation recorded %d passes on %s, want none", credit.passes, child)
	}
	for _, pull := range credit.pulls {
		if merge := pull.DeliveryMerge(); merge != "" {
			t.Errorf("cancellation gave %s protected delivery %s", child, merge)
		}
	}
	for _, attempt := range credit.attempts {
		if attempt.Delivered {
			t.Errorf("cancellation credited delivery to %s attempt %s", child, attempt.ID)
		}
	}
	return credit
}

// requireCancellationCreditVisible reads the surfaces assertNoCancellationCredit reads and requires each
// to show credit: a stored pass, a protected merge and the delivered attempt.
func requireCancellationCreditVisible(t *testing.T, database *store.Store, issue, attempt string) {
	t.Helper()
	credit := readCancellationCredit(t, database, issue)
	var merges, delivered []string
	for _, pull := range credit.pulls {
		if merge := pull.DeliveryMerge(); merge != "" {
			merges = append(merges, merge)
		}
	}
	for _, a := range credit.attempts {
		if a.Delivered {
			delivered = append(delivered, a.ID)
		}
	}
	t.Logf("CAPACITY_NOTICE_CREDIT_VISIBLE claim=verified-close-credit issue=%s issues=%d passes=%d pulls=%d delivery_merges=%v attempts=%d delivered_attempts=%v",
		issue, credit.issues, credit.passes, len(credit.pulls), merges, len(credit.attempts), delivered)
	if credit.issues != 1 || credit.passes == 0 || len(merges) == 0 || !slices.Contains(delivered, attempt) {
		t.Errorf("CAPACITY_NOTICE_INCOMPLETE credit-not-observable the no-credit surfaces show no credit for verified, delivered work on %s: issues=%d passes=%d delivery_merges=%v delivered_attempts=%v, want attempt %s delivered",
			issue, credit.issues, credit.passes, merges, delivered, attempt)
	}
}
