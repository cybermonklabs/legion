package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestADeliveredFailureLeavesNoCycleBeforeItsCorrection drives the owner's named cycle shape: a's
// work is on main, its only independent check — c's review — failed it, so a stays passed for
// good (a failure is never a pass) and its debt moves to corrective work. c proceeds to its merge.
// If the change could only end, and the corrective next change only start, once every task is
// done, a would hold the very change that owes its pass. This reads where the issue stands once
// c's merge lands.
//
// Measured: after c's merge the issue is in verifying with c done, a passed and one defect open.
// startChangeIfDue first starts nothing, for two holds that do not name a: one open run (the retro
// beside the merge) and checks not yet read. Once the retro reports and the checks are read, the
// corrective change starts as generation 2 and carries a's defect, although a stays passed in
// generation 1. Control: a guard that also requires every task done refuses it, and this goes red.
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
	runs := cycleOpenRuns(t, f)
	t.Logf("startChangeIfDue started %t; open runs %+v", started, runs)
	_ = issue
	if len(runs) == 1 {
		t.Logf("the retro's report: %+v", applyFactsRaw(t, f.pool, f.engine)("retro-report", intake.RetroReport{Issue: f.issue.Key,
			Claim: runs[0].Claim, Generation: 1, PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan put the tests first."}}))
	}
	answer := answerOf(f.issue.Key, nil)
	t.Logf("the read of the checks: %+v", applyFactsRaw(t, f.pool, f.engine)("checks-read", intake.CloseChecksRead{Issue: f.issue.Key,
		Generation: 1, ReadAt: stepClock.Add(time.Second), Answer: &answer}))
	issue2 := issueOf(t, f.pool, f.engine, f.issue.Key)
	t.Logf("after the retro's report and the read of the checks: issue phase %s generation %d next change %d; open runs %+v",
		issue2.Phase, issue2.Generation, issue2.NextChange, cycleOpenRuns(t, f))
	if issue2.Generation != 2 || issue2.NextChange != 2 {
		t.Fatalf("the issue stands at generation %d with next change %d once its runs ended and its checks were read; want the corrective change, generation 2, started although a stays passed: a stuck input must not hold the change that owes its pass",
			issue2.Generation, issue2.NextChange)
	}
	var carried int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'notice'
		and payload->>'kind' = 'next-change' and payload->>'reason' like '%failed task a, whose work is already on main%'`, f.issue.Key).Scan(&carried); err != nil {
		t.Fatal(err)
	}
	if carried != 1 {
		t.Errorf("%d next-change notices carry a's defect; want the one: the corrective change is the one that owes a's independent pass", carried)
	}

	// The corrective task: the architect gives generation 2 a minimal plan through registration — one
	// task that implements and an independent tester — and its first turn must start.
	corrective := plan.Task{ID: "a", Text: "Correct the defect a's reviewer found.", Steps: []plan.Step{{Role: "implementer"}, {Role: "tester"}}}
	given := applyFactsRaw(t, f.pool, f.engine)("corrective-plan", ownersPlan(t, f.issue.Key, 2, 1, corrective))
	t.Logf("the corrective plan: %+v", given)
	if given.Refusal != nil || given.Duplicate {
		t.Fatalf("the corrective plan was not taken: %+v", given)
	}
	firstStep(t, f.pool, f.engine, f.issue.Key)
	gen2 := issueOf(t, f.pool, f.engine, f.issue.Key)
	runs2 := cycleOpenRuns(t, f)
	t.Logf("after the corrective plan: issue phase %s generation %d; open runs %+v", gen2.Phase, gen2.Generation, runs2)
	if len(runs2) != 1 || runs2[0].Ref.Generation() != 2 || runs2[0].Ref.Task().String() != "a" || runs2[0].Ref.Kind() != record.PlaceStep ||
		runs2[0].Role != claim.RoleImplementer {
		t.Fatalf("the open runs after the corrective plan = %+v; want the corrective task's first turn: generation 2, task a, its implementing step", runs2)
	}

	// The old report cannot pass the corrective work. Generation 1 holds a pass of a at the place
	// generation 2's tester stands, so its attester resolves to an agent that wrote none of a — the
	// old evidence at its most dangerous — and generation 2's a has passed its implementation at a
	// new head. Two checks refuse the old pass, each masking the other: evidence is read per
	// generation, and a pass of another head is not current. Only a decision blind to both goes red. Until a fresh independent pass of generation 2's a stands, the corrective merge is
	// refused; once one stands, it is not.
	records := record.NewStore()
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		if err := records.PutAttestation(t.Context(), tx, record.Attestation{Issue: f.issue.Key, Generation: 1, Task: "a", Attester: "a",
			Position: 2, Entry: 1, SourceHead: "head-a", ReadHead: "head-a", Verdict: "pass", Report: "old-review"}); err != nil {
			return err
		}
		return records.SetPassedHead(t.Context(), tx, f.issue.Key, 2, "a", "head-a2")
	})
	independent := func(what string) bool {
		t.Helper()
		var stands bool
		seedRecord(t, f.pool, func(tx pgx.Tx) error {
			stored, err := records.Plan(t.Context(), tx, f.issue.Key, 2)
			if err != nil {
				return err
			}
			evidence, err := records.Attestations(t.Context(), tx, f.issue.Key, 2)
			if err != nil {
				return err
			}
			stands = everyMergedImplementationIndependent(stored, "a", evidence, nil)
			t.Logf("%s: generation 2 evidence %d rows; the corrective merge independently attested %t", what, len(evidence), stands)
			return nil
		})
		return stands
	}
	if independent("with only generation 1's pass of a") {
		t.Errorf("the corrective merge reads independently attested on generation 1's pass of a: the old report must not pass the corrective work")
	}
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return records.PutAttestation(t.Context(), tx, record.Attestation{Issue: f.issue.Key, Generation: 2, Task: "a", Attester: "a",
			Position: 2, Entry: 1, SourceHead: "head-a2", ReadHead: "head-a2", Verdict: "pass", Report: "fresh-test"})
	})
	if !independent("with a fresh pass of generation 2's a by its tester") {
		t.Errorf("the corrective merge does not read independently attested once its own tester passed it: a fresh independent pass must clear it")
	}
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
