package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestSameHeadAttestersReturnBothReportsWhenOnlyOwnRerunFails(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"integration_pass_first", "own_failure_first"} {
		t.Run(order, func(t *testing.T) {
			w, peer, own := openReturnPlan(t, true, false)
			before := w.tasks()[returnsInput].Counts.Pass
			const failed, passed = "own-rerun-found-defect", "integration-reproduced-no-defect"
			ownFails := func() {
				mustTake(t, failed, w.report(returnsInput, own, returnsHead1, "fail", failed, returnsInput))
			}
			peerPasses := func() {
				mustTake(t, passed, w.report(returnsSink, peer, returnsHead1, "pass", passed))
			}
			first, second := peerPasses, ownFails
			if order == "own_failure_first" {
				first, second = second, first
			}
			first()
			if after, starts := w.tasks()[returnsInput], taskStarts(t, w.pool, w.issue.Key, returnsInput); after.State != record.TaskPassed || after.Counts.Pass != before || len(starts) != 0 {
				t.Fatalf("one of two reports at %s left task %s with %d returns and starts %v; want it passed with %d returns and no start", returnsHead1, after.State, after.Counts.Pass, starts, before)
			}
			second()
			w.onlyReturn(returnsInput, 1, before+1, `{"finding":"`+failed+`"}`, `{"finding":"`+passed+`"}`)
		})
	}
}

func TestSupersededFailureAtTheSameHeadDoesNotReturnPassingWork(t *testing.T) {
	t.Parallel()
	w, peer, own := openReturnPlan(t, true, false)
	before := w.tasks()
	seedRecord(t, w.pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		if err := w.engine.store.PutAttestation(ctx, tx, record.Attestation{
			Issue: w.issue.Key, Generation: w.issue.Generation, Task: returnsInput, Attester: returnsSink,
			Position: 1, Entry: peer.Entry.Entry, Attempt: before[returnsSink].JoinAttempt,
			SourceHead: returnsHead1, ReadHead: returnsHead1, Verdict: "fail", Report: "failure-before-rejoin",
		}); err != nil {
			return err
		}
		_, err := w.engine.store.WaitForJoin(ctx, tx, w.issue.Key, w.issue.Generation, returnsSink, stepClock)
		return err
	})
	integration := w.tasks()[returnsSink]
	if integration.JoinAttempt != before[returnsSink].JoinAttempt+1 || integration.StepWait != record.StepWaitJoin {
		t.Fatalf("the earlier failure was not superseded by a new join: %+v", integration)
	}
	w.pass(returnsInput, own, "own-pass-after-peer-rejoined")
	after := w.tasks()[returnsInput]
	if after.State != record.TaskPassed || after.Place != before[returnsInput].Place ||
		after.Counts.Pass != before[returnsInput].Counts.Pass || len(after.Reruns) != 0 {
		t.Fatalf("the earlier attempt returned the passing input: state %s, place %+v, returns %d (was %d), reruns %v",
			after.State, after.Place, after.Counts.Pass, before[returnsInput].Counts.Pass, after.Reruns)
	}
}

func TestPassedTaskRerunAcceptsRewrittenOwnHead(t *testing.T) {
	t.Parallel()
	const base, work, integration = "base", "work", "integration"
	const baseHead, oldHead, newHead = "head-base", "head-work", "rewritten-work"
	w := newReturnWalk(t,
		planTask{id: base, steps: []string{"acceptance:owner"}, agents: []claim.Agent{"architect"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: work, steps: []string{"implementer", "tester"}, agents: []claim.Agent{"impl-work", "test-work"},
			needs: []string{base}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: integration, steps: []string{"tester"}, agents: []claim.Agent{"test-integration"},
			needs: []string{work}, attests: []string{work}, state: record.TaskWaiting},
	)
	w.check(oldHead)
	w.pass(work, w.take(work, claim.RoleImplementer, 1), "implementation-before-rewrite")
	initial := w.take(work, claim.RoleTester, 2)
	w.pass(work, initial, "pass-before-rewrite")
	before := w.tasks()[work]
	if before.State != record.TaskPassed || before.Merges || before.MergePull != 0 || before.PassedHead != oldHead || before.JoinedInputs[base] != baseHead {
		t.Fatalf("before the rewrite, work = %+v; want a passed task at %s with %s joined and no independent merge", before, oldHead, baseHead)
	}
	pr := w.pulls[work]
	mustTake(t, "new work replaces the passed head", w.apply("rewrite-work", intake.PullRequestSynchronized{
		Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Before: oldHead, HeadSHA: newHead,
		Commits: &intake.HeadCommits{From: oldHead, To: newHead, NewWork: true},
	}))
	w.check(newHead)
	rerun := w.take(work, claim.RoleTester, 2)
	if rerun.StartCommit != newHead || rerun.Entry.Entry == initial.Entry.Entry {
		t.Fatalf("rerun = %+v; want a new tester entry at %s", rerun, newHead)
	}

	// Rewriting the task's own work does not prove that the new head contains a needed task.
	if got := w.report(work, rerun, newHead, "pass", "unproved-base"); got.Refusal == nil || got.Refusal.Status != 409 ||
		got.Refusal.Code != "ATTESTATION_OLD_HEAD" || !strings.Contains(got.Refusal.Message, "task "+base+" at "+baseHead) {
		t.Fatalf("new head without ancestry proof of %s = %+v (refusal %+v); want ATTESTATION_OLD_HEAD naming that input", baseHead, got, got.Refusal)
	}
	if kept := w.run(work, 2); kept.Ref != rerun.Ref || kept.Mark != record.RunOpen {
		t.Fatalf("refusal changed the open rerun: %+v; want entry %d still open", kept, rerun.Entry.Entry)
	}

	attempt := w.tasks()[work].JoinAttempt
	const report = "pass-of-rewritten-work"
	mustTake(t, "rerun at the rewritten head with proof of the retained input", w.apply(report, intake.HandoffComplete{
		Issue: w.issue.Key, Generation: w.issue.Generation, Task: work, Role: rerun.Role, Claim: rerun.Claim, Entry: rerun.Entry.Entry,
		Commit: newHead, Verdict: "pass", Summary: report, HandoffRecord: report, HandoffVersion: 1,
		AttestationRead: &intake.AttestationRead{Task: work, Position: 2, Entry: rerun.Entry.Entry, Attempt: attempt,
			Head: newHead, Inputs: map[string]string{base: baseHead, work: newHead}},
	}))
	after := w.tasks()[work]
	if after.State != record.TaskPassed || after.PassedHead != newHead || after.JoinedHead != newHead || after.JoinedInputs[base] != baseHead ||
		after.Counts.Pass != before.Counts.Pass || len(after.Reruns) != 0 {
		t.Errorf("after the rerun, work = %+v; want it still passed at %s with %s joined, no return and no pending rerun", after, newHead, baseHead)
	}
	seedRecord(t, w.pool, func(tx pgx.Tx) error {
		evidence, err := w.engine.store.Attestations(t.Context(), tx, w.issue.Key, w.issue.Generation)
		if err != nil {
			return err
		}
		reports := 0
		for _, a := range evidence {
			if a.Attester != work || a.Position != 2 || a.Entry != rerun.Entry.Entry {
				continue
			}
			reports++
			if a.Task != work || a.ReadHead != newHead || a.SourceHead != newHead || a.Verdict != "pass" || a.Report != report {
				t.Errorf("rerun evidence = %+v; want a pass of %s at %s, not an attestation of its need", a, work, newHead)
			}
		}
		if reports != 1 {
			t.Errorf("rerun entry %d stored %d attestations; want one", rerun.Entry.Entry, reports)
		}
		return nil
	})
}

func TestOlderIntegrationFailureReturnsWhileNewHeadRerunIsActive(t *testing.T) {
	t.Parallel()
	w, peer, rerun := openReturnPlan(t, false, false)
	before, integration := w.tasks()[returnsInput], w.tasks()[returnsSink]
	activePeer := w.run(returnsSink, 1)
	if before.State != record.TaskPassed || before.Merges || before.MergePull != 0 || integration.JoinedInputs[returnsInput] != returnsHead0 ||
		peer.StartCommit != returnsHead0 || activePeer.Ref != peer.Ref || activePeer.Mark != record.RunOpen || rerun.StartCommit != returnsHead1 {
		t.Fatalf("before the failure, input = %+v, integration joins %v, runs at %q and %q; want an open integration read of %s and an active own rerun at %s",
			before, integration.JoinedInputs, peer.StartCommit, rerun.StartCommit, returnsHead0, returnsHead1)
	}
	prior := taskRoleRow(t, w.pool, w.engine, w.issue.Key, returnsInput, claim.RoleTester)
	const report = "integration-failed-on-the-previous-head"
	mustTake(t, report, w.report(returnsSink, peer, returnsHead0, "fail", report, returnsInput))
	w.onlyReturn(returnsInput, 3, before.Counts.Pass+1, report)
	if ended := w.run(returnsInput, 2); ended.Ref != rerun.Ref || ended.Mark == record.RunOpen {
		t.Errorf("new-head rerun after the return = %+v; want entry %d ended without reporting", ended, rerun.Entry.Entry)
	}
	if kept := taskRoleRow(t, w.pool, w.engine, w.issue.Key, returnsInput, claim.RoleTester); kept.HandoffCommit != prior.HandoffCommit || kept.Verdict != prior.Verdict {
		t.Errorf("old tester report changed on return: was (%s, %s), now (%s, %s)", prior.HandoffCommit, prior.Verdict, kept.HandoffCommit, kept.Verdict)
	}
}
