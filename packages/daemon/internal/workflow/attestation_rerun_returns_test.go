package workflow

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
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

func TestPassedReviewRerunWaitsForAndUsesItsForwardComparison(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		carries      bool
		beforeAnswer string
	}{
		{name: "only_merges_of_main", carries: true},
		{name: "comparison_finds_new_work"},
		{name: "a_second_forward_merge", carries: true, beforeAnswer: "head"},
		{name: "an_undecided_answer", carries: true, beforeAnswer: "undecided"},
		{name: "a_base_edit_while_the_reviewer_waits", carries: true, beforeAnswer: "base"},
		{name: "a_lingering_tree_does_not_discard_the_read", carries: true, beforeAnswer: "linger"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const work, original, readHead, moved = "work", "head-work", "implementation-two", "head-moved"
			w := newReturnWalk(t,
				planTask{id: work, steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"impl-work", "review-work"},
					state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "integration", steps: []string{"tester"}, agents: []claim.Agent{"test-integration"},
					needs: []string{work}, attests: []string{work}, state: record.TaskWaiting},
			)
			pr := w.pulls[work]
			base := "main"
			if !tc.carries {
				// The push classifier reads the default branch, but the comparison
				// uses this pull request's different base.
				base = "release"
			}
			move := func(from, to string, newWork bool) {
				t.Helper()
				mustTake(t, "synchronize "+to, w.apply("sync-"+to, intake.PullRequestSynchronized{
					Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: base, Before: from, HeadSHA: to,
					Commits: &intake.HeadCommits{From: from, To: to, NewWork: newWork},
				}))
			}
			clean := func(head, base string) {
				t.Helper()
				w.check(head)
				mustTake(t, "record clean merge state for "+head, w.apply("clean-"+head, intake.PullRequestMergeability{
					Repo: pr.Repo, Number: pr.Number, HeadSHA: head, Base: base,
					Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
				}))
			}
			w.check(original)
			w.pass(work, w.take(work, claim.RoleImplementer, 1), "implementation")
			first := w.take(work, claim.RoleReviewer, 2)
			clean(original, "main")
			mustTake(t, "initial review", w.apply("initial-review", reviewCompletionOfRun(w.issue.Key, first, original, "pass")))
			before := w.tasks()[work]
			if before.State != record.TaskPassed || before.Merges || before.MergePull != 0 {
				t.Fatalf("work = %+v, want a passed task without its own merge", before)
			}

			move(original, readHead, true)
			w.check(readHead)
			rerun := w.take(work, claim.RoleReviewer, 2)
			if rerun.StartCommit != readHead || rerun.Entry.Entry == first.Entry.Entry {
				t.Fatalf("review rerun = %+v, want a new entry reading %s", rerun, readHead)
			}
			// The head event does not carry a saved answer to the rerun's exact comparison.
			move(readHead, moved, false)
			clean(moved, base)
			answer := func(read record.ForwardMergeRead, carries bool) {
				t.Helper()
				mustTake(t, "answer the recorded comparison", w.apply("review-forward-"+read.ID, intake.ForwardMergeComputed{
					Issue: w.issue.Key, Read: read, Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "main-head",
						From: read.From, To: read.Head, BaseMergesOnly: &carries, ConflictMerges: []string{}},
				}))
			}
			// An earlier pass can ask for a comparison before the active review
			// reports. Leave that read pending in the new-work case.
			var earlier *record.ForwardRead
			if prior := pullRequestsOf(t, w.pool, w.issue.Key)[pr.Number].ForwardRead; prior != nil && prior.Answer == nil {
				if !prior.Carry || prior.From != original || prior.Head != moved {
					t.Fatalf("unexpected prior comparison: %+v", prior)
				}
				if tc.carries {
					answer(prior.ForwardMergeRead, false)
				} else {
					earlier = prior
				}
			}
			mark := lastOutboxID(t, w.pool)
			report := reviewCompletionOfRun(w.issue.Key, rerun, readHead, "pass")
			report.HandoffRecord = "review-rerun"
			got := w.apply("review-rerun", report)
			if got.Refusal == nil || got.Refusal.Code != "REVIEW_HEAD_CHECK_PENDING" || got.Duplicate || !got.Unspent {
				t.Fatalf("review with no comparison = %+v (refusal %+v), want pending and unspent", got, got.Refusal)
			}
			if kept := w.run(work, 2); kept.Ref != rerun.Ref || kept.Mark != record.RunOpen {
				t.Fatalf("requesting the comparison replaced the active rerun: %+v", kept)
			}
			var queued record.ForwardMergeRead
			payloads := payloadsSince(t, w.pool, mark)
			for _, payload := range payloads {
				if read, ok := payload.(record.ForwardMergeRead); ok && read.Carry && read.Task == work &&
					read.Repo == pr.Repo && read.Number == pr.Number && read.From == readHead && read.Head == moved {
					if queued.ID != "" {
						t.Fatalf("the same comparison was queued twice: %+v and %+v", queued, read)
					}
					queued = read
				}
			}
			if queued.ID == "" {
				pull := pullRequestsOf(t, w.pool, w.issue.Key)[pr.Number]
				t.Fatalf("refused review did not queue a comparison from %s to %s: held %+v, queued %+v",
					readHead, moved, pull.ForwardRead, payloads)
			}
			if queued.BaseBranch != base {
				t.Fatalf("comparison used base %s, want the pull request base %s", queued.BaseBranch, base)
			}
			if earlier != nil {
				answer(earlier.ForwardMergeRead, false)
				held := pullRequestsOf(t, w.pool, w.issue.Key)[pr.Number].ForwardRead
				if held == nil || held.ID != queued.ID || held.Answer != nil || w.run(work, 2).Ref != rerun.Ref {
					t.Fatalf("an answer for a superseded comparison changed the pending review: %+v", held)
				}
			}
			headAt := moved
			if tc.beforeAnswer == "linger" {
				seedRecord(t, w.pool, func(tx pgx.Tx) error {
					ready, err := ForwardMergeReadAt(t.Context(), w.engine.store, tx, w.issue.Key, queued)
					if ready == nil || err != nil {
						t.Fatalf("the pending read is not executable before linger: row %+v, error %v", ready, err)
					}
					if _, err := tx.Exec(t.Context(), "update issues set linger_until = $1 where key = $2", stepClock, w.issue.Tree); err != nil {
						return err
					}
					ready, err = ForwardMergeReadAt(t.Context(), w.engine.store, tx, w.issue.Key, queued)
					if ready != nil || !errors.Is(err, wait.ErrWaiting) {
						t.Fatalf("the read during linger returned row %+v, error %v; want the outbox to classify it as a wait", ready, err)
					}
					_, err = tx.Exec(t.Context(), "update issues set linger_until = null where key = $1", w.issue.Tree)
					return err
				})
			} else if tc.beforeAnswer != "" {
				mark := lastOutboxID(t, w.pool)
				switch tc.beforeAnswer {
				case "head":
					headAt = "head-moved-again"
					move(moved, headAt, false)
				case "base":
					base = "release"
					mustTake(t, "change only the pull request base", w.apply("base-edited", intake.PullRequestBaseEdited{
						Repo: pr.Repo, Number: pr.Number, Base: base,
					}))
				case "undecided":
					mustTake(t, "record an unsettled comparison answer", w.apply("unsettled-"+queued.ID, intake.ForwardMergeComputed{
						Issue: w.issue.Key, Read: queued, Answer: dispatch.ForwardMergeAnswer{From: readHead, To: moved, Reason: "no answer"},
					}))
				}
				held := pullRequestsOf(t, w.pool, w.issue.Key)[pr.Number].ForwardRead
				if held == nil || held.Rerun == nil || held.Rerun.Claim != string(rerun.Claim) ||
					held.Rerun.Entry != rerun.Entry.Entry || held.From != readHead || held.Head != headAt ||
					held.BaseBranch != base || held.ID == queued.ID || held.Answer != nil {
					t.Fatalf("after %s: comparison %+v, want a fresh read from %s to %s on %s for the same entry",
						tc.beforeAnswer, held, readHead, headAt, base)
				}
				found := false
				for _, payload := range payloadsSince(t, w.pool, mark) {
					if queued, ok := payload.(record.ForwardMergeRead); ok && queued == held.ForwardMergeRead {
						found = true
					}
				}
				if !found {
					t.Fatalf("the replacement comparison was recorded but not queued: %+v", held)
				}
				answer(queued, false)
				current := pullRequestsOf(t, w.pool, w.issue.Key)[pr.Number].ForwardRead
				if current == nil || current.ID != held.ID || current.Answer != nil || w.run(work, 2).Ref != rerun.Ref {
					t.Fatalf("the stale negative answer changed the run or its new comparison: %+v", current)
				}
				queued = held.ForwardMergeRead
				if tc.beforeAnswer == "head" {
					clean(headAt, base)
				}
			}
			mark = lastOutboxID(t, w.pool)
			answer(queued, tc.carries)

			notices := 0
			for _, payload := range payloadsSince(t, w.pool, mark) {
				if notice, ok := payload.(record.CapPrompt); ok && notice.Claim == rerun.Claim &&
					notice.Role == rerun.Role && strings.Contains(notice.Body, "Retry the same") &&
					strings.Contains(notice.Body, readHead) {
					notices++
				}
			}
			if !tc.carries {
				task := w.tasks()[work]
				if task.State != record.TaskPassed || task.Place != before.Place || task.Counts.Pass != before.Counts.Pass ||
					task.PassedHead != moved || len(task.Reruns) != 1 || task.Reruns[0] != 2 {
					t.Fatalf("new work did not reset the open review in place at %s: %+v", moved, task)
				}
				replacement := w.take(work, claim.RoleReviewer, 2)
				if replacement.Claim != rerun.Claim || replacement.Ref == rerun.Ref || replacement.StartCommit != moved || notices != 0 {
					t.Fatalf("want a replacement entry of the same claim at %s and no retry of the old report: %+v, notices %d",
						moved, replacement, notices)
				}
				if got = w.apply("review-rerun", report); got.Refusal == nil || got.Refusal.Code != "HANDOFF_STALE_ENTRY" || !got.Unspent {
					t.Fatalf("earlier report after the replacement began = %+v (refusal %+v), want an unspent stale-entry refusal", got, got.Refusal)
				}
				mustTake(t, "review the replacement work", w.apply("replacement-review", reviewCompletionOfRun(w.issue.Key, replacement, moved, "pass")))
				return
			}
			if notices != 1 {
				t.Fatalf("the forward answer queued %d retry notices for claim %s at %s, want one", notices, rerun.Claim, readHead)
			}
			mark = lastOutboxID(t, w.pool)
			got = w.apply("review-rerun", report)
			mustTake(t, "retry the same review after the forward answer", got)
			kept := w.run(work, 2)
			after := w.tasks()[work]
			pull := pullRequestsOf(t, w.pool, w.issue.Key)[pr.Number]
			if kept.Ref != rerun.Ref || kept.Mark != record.RunEnded || kept.EndCommit != readHead ||
				after.State != record.TaskPassed || after.Place != before.Place || after.Counts.Pass != before.Counts.Pass ||
				after.PassedHead != readHead || after.JoinedHead != headAt || len(after.Reruns) != 0 ||
				pull.HeadSHA != headAt || pull.Approval == nil || !pull.Approval.Yes || pull.Approval.Head != readHead {
				t.Fatalf("the retry did not end the original review at %s and keep the task passed: run %+v, task %+v, approval %+v",
					readHead, kept, after, pull.Approval)
			}
			for _, payload := range payloadsSince(t, w.pool, mark) {
				if start, ok := payload.(record.SuperviseRequest); ok && start.Op == "start" && start.PlanTask == work && start.Role == claim.RoleReviewer {
					t.Fatalf("the forward merge queued another review: %+v", start)
				}
			}
		})
	}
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
