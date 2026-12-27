package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestADeliveredFailureLeavesNoCycleBeforeItsCorrection drives the owner's named cycle shape: a's
// work is on main, its only independent check — c's review — failed it, so a stays passed for
// good (a failure is never a pass) and its debt moves to corrective work. c proceeds to its merge.
// If the change could only end, and the corrective next change only start, once every task is
// done, a would hold the very change that owes its pass. This reads where the issue stands once
// c's merge lands.
//
// WIP, measured so far (no assertion yet): after c's merge the issue is in verifying, c is done, a
// is passed, one defect is open, and startChangeIfDue starts nothing because one run is open (the
// retro beside the merge, opened when c moved into merging) and the check read is not yet due.
// Neither hold names a. Still to do: end the retro and answer the checks, then require the next
// change to START (criterion 3); if a's standing passed state then holds it, that is the cycle.
func TestADeliveredFailureLeavesNoCycleBeforeItsCorrection(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
	f.useMergedFailureHead()
	a := f.pulls["a"]
	a.State = record.PullRequestMerged
	seedPR(t, f.pool, a)
	pr := f.pulls["c"]
	mustTake(t, "the rejection", applyFactsRaw(t, f.pool, f.engine)("rejection", intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number,
		State: "changes_requested", CommitID: mergedFailureHead, HeadSHA: mergedFailureHead, Author: "maintainer", AuthorCanWrite: true, Body: "A fails."}))
	report := completedBy(t, f.issue.Key, claim.RoleReviewer, "rev-c", "c", "")
	report.Commit, report.HandoffRecord, report.Summary = mergedFailureHead, "review-report", "done"
	report.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer).Entry.Entry
	mustTake(t, "C's report", completeRaw(t, f.pool, f.engine, report.HandoffRecord, report))
	read, asked := f.queuedRead("c")
	if !asked {
		t.Fatal("no read of c's head was asked")
	}
	f.answerRead(read, mergedFailureHead, map[string]string{"a": "head-a"}, map[string]string{"a": "head-a", "head:c": mergedFailureHead})
	settle := func(key string) {
		t.Helper()
		applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) error {
			return f.engine.coreEvents.Settle(ctx, tx, f.issue.Key, key)
		})
	}
	settle("settle:after-read")
	log := func(at string) record.Issue {
		t.Helper()
		issue := issueOf(t, f.pool, f.engine, f.issue.Key)
		tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
		t.Logf("%s: issue phase %s generation %d next change %d; a %s at %+v; c %s at %+v wait %q; mergers of c %d",
			at, issue.Phase, issue.Generation, issue.NextChange, tasks["a"].State, tasks["a"].Place, tasks["c"].State,
			tasks["c"].Place, tasks["c"].StepWait, len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "c")))
		return issue
	}
	log("after c's read")

	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleMerger)
	merger := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleMerger)
	merged := completedBy(t, f.issue.Key, claim.RoleMerger, "merger", "c", "")
	merged.Commit, merged.HandoffRecord, merged.Claim, merged.Entry = mergedFailureHead, "merge-report", merger.Claim, merger.Entry.Entry
	t.Logf("c's merger completion: %+v", completeRaw(t, f.pool, f.engine, merged.HandoffRecord, merged))
	mustTake(t, "the merge of c's pull request", applyFactsRaw(t, f.pool, f.engine)("merged-c", intake.PullRequestMerged{Repo: pr.Repo,
		Number: pr.Number, MergeSHA: "merge-c", HeadSHA: mergedFailureHead, Base: pr.Base, MergedAt: stepClock}))
	settle("settle:after-merge")
	log("after c's merge")
	var open int
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		defects, err := record.NewStore().OpenDefects(context.Background(), tx, f.issue.Key)
		open = len(defects)
		return err
	})
	t.Logf("open defects after c's merge: %d", open)
	var started bool
	applyInTx(t, f.pool, f.engine, func(ctx context.Context, tx pgx.Tx) (err error) {
		started, err = f.engine.startChangeIfDue(ctx, tx, f.issue.Key)
		return err
	})
	issue := log("after the next change was asked for")
	t.Logf("startChangeIfDue started %t; open runs %d", started, len(cycleOpenRuns(t, f)))
	_ = issue
}

func cycleOpenRuns(t *testing.T, f *attestationFixture) []record.Run {
	t.Helper()
	var runs []record.Run
	seedRecord(t, f.pool, func(tx pgx.Tx) (err error) {
		runs, err = record.NewStore().OpenRuns(context.Background(), tx, []string{f.issue.Key})
		return err
	})
	return runs
}
