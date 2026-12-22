package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// While the issue's merging task m verifies, nothing returns an input, so r's failure of a holds a
// where it stands and r waits for the verifying. The hold moves no task: only the two waits
// change. The issue must still stand where its tasks put it, in verifying (derivedStanding reads a
// running task held for the verifying as passed), where its close reaches it: the read of its
// checks closes it, and the close leaves no task waiting. The fault it catches is review 11141's
// must-change on e199b683: the core's save wrote the issue's standing only on a move, so the copy
// stayed at r's phase, testing, where no close, next change or tell reaches the issue.
func TestTheHoldWhileATaskVerifiesStandsTheIssueInVerifyingAndCloses(t *testing.T) {
	t.Parallel()
	rig, gen := heldWhileVerifying(t)
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after r failed a the issue stands in %s with own state %q, want verifying: the hold moved no task, "+
			"and r, held for the verifying, reads as passed", issue.Phase, issue.OwnState)
	}
	closeFromVerifying(t, rig, gen)
}

// The split record main leaves: the issue's merging task m verifies, and main's unguarded settle
// rejoined r, a tester of a, which runs again. On main, r's failure of a sent a back to its
// implementation step while the issue's own state stayed verifying: the issue stood at
// implementing, where no close, next change or tell reached it. This engine no longer writes that
// record (TestTheHoldWhileATaskVerifiesStandsTheIssueInVerifyingAndCloses), but the record main
// already wrote still exists, so the test writes it by hand after the hold and runs the walk from
// it: a passes again at head-a, the issue stands in verifying, the read of its checks closes it,
// and the close leaves no task waiting.
func TestTheSplitRecordMainLeavesStillClosesFromVerifying(t *testing.T) {
	t.Parallel()
	rig, gen := heldWhileVerifying(t)

	// The record main's unguarded settle left: a back at its implementation step, running, its
	// pass raised, and r waiting for its attestation. The rows put the issue at implementing while
	// its own state is verifying, which is the split.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks
			set state = case task when 'a' then 'running' else state end,
				pass = case task when 'a' then 1 else pass end,
				step_wait = case task when 'a' then '' else 'attestation' end,
				step_wait_since = case task when 'a' then null else step_wait_since end
			where issue = $1 and generation = $2 and task in ('a', 'r')`, waitRoot, int64(gen))
		return err
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "impl-a"), record.RunEntry{Entry: 2}, stepClock, true)
	standAsRows(t, rig.pool, waitRoot)
	if issue := rig.issue(waitRoot); issue.Phase != phase.Implementing || issue.OwnState != record.IssueVerifying {
		t.Fatalf("the seeded record stands in %s with own state %q, want the split: implementing, own state verifying",
			issue.Phase, issue.OwnState)
	}

	// a passes again at head-a.
	again := completedBy(t, waitRoot, claim.RoleImplementer, "impl-a", "a", "")
	again.Generation, again.Commit, again.HandoffRecord = gen, "head-a", "a-again"
	again.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "a", claim.RoleImplementer).Entry.Entry
	mustTake(t, "a's implementation again at head-a", applyFactsRaw(t, rig.pool, rig.engine)("a-again", again))
	if a := tasksOf(t, rig.pool, rig.engine, waitRoot)["a"]; a.State != record.TaskPassed || a.PassedHead != "head-a" {
		t.Fatalf("a after its implementation again at head-a = %s at %+v waiting for %q, passed head %q; want it passed at head-a",
			a.State, a.Place, a.StepWait, a.PassedHead)
	}
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after a passed again the issue stands in %s with own state %q, and r is %+v; want it in verifying, where its close reaches it",
			issue.Phase, issue.OwnState, tasksOf(t, rig.pool, rig.engine, waitRoot)["r"])
	}
	closeFromVerifying(t, rig, gen)
}

// A hold the settle alone makes, with no report: while m verifies, r, a tester of a, runs at its
// step waiting for its attestation, its row failed, and a passed. The settle's attestation pass
// would rejoin r (rejoinAttester); while a task verifies it holds r instead, and r waits for the
// verifying. That changes only r's wait, and the issue's copy must follow it from testing, r's
// phase, to verifying. The control in the same walk is the state before the settle: the copy at
// testing, where r's attestation wait puts it.
func TestASettleOnlyHoldWhileATaskVerifiesStandsTheIssueInVerifying(t *testing.T) {
	t.Parallel()
	rig, gen := verifyingBesideAAndR(t)

	// r runs at its step waiting for its attestation, its tester's row failed.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if _, err := tx.Exec(ctx, `update plan_tasks set state = 'running', step_wait = 'attestation', step_wait_since = $3
			where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen), stepClock); err != nil {
			return err
		}
		phases, err := store.Phases(ctx, tx, waitRoot)
		if err != nil {
			return err
		}
		row := record.PhaseRow{Issue: waitRoot, Role: claim.RoleTester, StepTask: "r", StepPlace: 1, Claim: agentClaim(t, waitRoot, "test-r")}
		for _, stands := range phases {
			if stands.Role == claim.RoleTester && stands.StepTask == "r" && stands.StepPlace == 1 {
				row = stands
			}
		}
		row.Verdict, row.Summary, row.CompletedAt, row.HandoffRecord = "fail", "a fails its test", stepClock, "r-failed"
		return store.PutPhase(ctx, tx, row)
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "test-r"), record.RunEntry{Entry: 2}, stepClock, false)
	standAsRows(t, rig.pool, waitRoot)
	if issue := rig.issue(waitRoot); issue.Phase != phase.Testing || issue.OwnState != record.IssueVerifying {
		t.Fatalf("control: r waiting for its attestation stands the issue in %s with own state %q, want testing", issue.Phase, issue.OwnState)
	}

	// A fact that writes only the issue's record runs the settle (held_release_test.go).
	applyInTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.store.DeleteHandover(ctx, tx, waitRoot)
	})
	if r := tasksOf(t, rig.pool, rig.engine, waitRoot)["r"]; r.State != record.TaskRunning || r.StepWait != record.StepWaitVerifying {
		t.Fatalf("after the settle r = %s waiting for %q, want running and held for the verifying", r.State, r.StepWait)
	}
	if issue := rig.issue(waitRoot); issue.Phase != phase.Verifying || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after the settle held r the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
	}
}

// A passing read closes a lingering tree's member in verifying. If the close moves only m,
// the held running r still stands in testing and overwrites the member's done standing.
// The control is the same close with r passed.
func TestALingeringCloseOfAHeldIssueStandsDone(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{true, false} {
		name := "r held running for the verifying"
		if !held {
			name = "control: r passed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, gen := heldWhileVerifying(t)
			if !held {
				seedRecord(t, rig.pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(t.Context(), `update plan_tasks set state = 'passed', step_wait = '', step_wait_since = null
						where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen))
					return err
				})
				standAsRows(t, rig.pool, waitRoot)
			}
			member := rig.issue(waitRoot)
			if member.Phase != phase.Verifying || member.OwnState != record.IssueVerifying {
				t.Fatalf("before the close the issue stands in %s with own state %q, want verifying", member.Phase, member.OwnState)
			}

			treeRoot := "LEGION-207"
			until := rig.now.Add(time.Hour)
			seedAt(t, rig.pool, record.Issue{Key: treeRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: treeRoot,
				Project: member.Project, Title: "root", Generation: gen, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
				Rank: "U", LingerUntil: &until, LastDispatchSeq: 1}, phase.Done)
			member.Tree, member.Parent = treeRoot, &treeRoot
			seedIssue(t, rig.pool, member)
			// This project closes on the Dispatch check alone.
			rig.engine.cfg.ProductionCheckRole = ""
			suspensions := rig.rows(waitRoot, string(record.OutboxKindIssueSuspend))
			apply := applyFactsRaw(t, rig.pool, rig.engine)
			// The checks reader fills the base of an incomplete merge before reading its checks.
			merge := member.Merge
			merge.Base = member.DefaultBranch
			mustTake(t, "the member's merge snapshot read", apply("member-merge-snapshot", intake.MergeSnapshotRead{
				Issue: waitRoot, Generation: gen, Merged: true, Branch: claim.IssueBranch(waitRoot), Merge: merge,
			}))
			answer := answerOf(waitRoot, nil, passing("c-after", waitRootMerge))
			mustTake(t, "the passing read of the member's checks", apply("member-checks-passed", intake.CloseChecksRead{
				Issue: waitRoot, Generation: gen, ReadAt: rig.now.Add(time.Second), Answer: &answer,
			}))

			closed := rig.issue(waitRoot)
			if closed.ClosedOnChecksAt == nil {
				t.Errorf("the member was not marked closed on its checks; stored wait: %+v", rig.stored(waitRoot))
			}
			if got := rig.rows(waitRoot, string(record.OutboxKindIssueSuspend)); got != suspensions {
				t.Errorf("the member's close queued %d pod suspensions, want none in a lingering tree", got-suspensions)
			}
			if closed.Phase != phase.Done || closed.Status != "done" {
				t.Errorf("the lingering close wrote the issue at %s with status %q and own state %q; want done, status done",
					closed.Phase, closed.Status, closed.OwnState)
			}
			for id, task := range tasksOf(t, rig.pool, rig.engine, waitRoot) {
				if task.StepWait != record.StepWaitNone {
					t.Errorf("after the lingering close task %s is %s waiting for %q, want no task waiting", id, task.State, task.StepWait)
				}
			}
		})
	}
}

// verifyingBesideAAndR walks m into its merge beside a and r, a tester of a with its join of a at
// head-a and its pass of a at head-a (walkedMergeBesideTasks), merges m's own pull request and
// reports its retro, so m verifies and the issue stands in verifying; a and r then stand passed. The
// workflow core's final move counts only done tasks (R24), so a and r are done for the merge, the
// issue's last, and stood passed again through the record once the issue verifies (standPassed).
func verifyingBesideAAndR(t *testing.T) (*waitRig, uint64) {
	t.Helper()
	rig, retroClaim, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		{id: "r", steps: []string{"tester"}, agents: []claim.Agent{"test-r"}, needs: []string{"a"}, attests: []string{"a"}, state: record.TaskDone, place: stepPlace(1)},
	}, []string{"r"}, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
		Branch: claim.IssueBranch(waitRoot) + ".a", Base: "main", HeadSHA: "head-a", Failing: []string{}})
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.SetJoinedHeads(ctx, tx, waitRoot, gen, "r", "head-r", map[string]string{"a": "head-a"}); err != nil {
			return err
		}
		return store.PutAttestation(ctx, tx, record.Attestation{Issue: waitRoot, Generation: gen, Task: "a", Attester: "r",
			Position: 1, Entry: 1, SourceHead: "head-a", ReadHead: "head-r", Verdict: "pass"})
	})
	mergeOwnPullRequest(rig)
	mustTake(t, "m's retro report", reportRetro(rig, retroClaim, gen))
	standPassed(t, rig, gen, "a", "r")
	if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying || issue.Phase != phase.Verifying {
		t.Fatalf("after m's merge and its retro the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
	}
	return rig, gen
}

// heldWhileVerifying stands the issue in verifying beside a and r (verifyingBesideAAndR); seeds
// main's rejoin of r while m verifies, r running again at its step with its start taken; and
// applies r's failure of a. It asserts the hold: a stands passed and waits for the verifying, and r
// waits for it in place of its attestation.
func heldWhileVerifying(t *testing.T) (*waitRig, uint64) {
	t.Helper()
	rig, gen := verifyingBesideAAndR(t)

	// Main's rejoin of r while m verifies: r runs again at its step, its start taken.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks set state = 'running', step_wait = ''
			where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen))
		return err
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "test-r"), record.RunEntry{Entry: 2}, stepClock, true)
	standAsRows(t, rig.pool, waitRoot)

	// r fails a. The guard holds each input the failure would return: a stands passed, waiting for
	// the verifying, and r waits for it in place of its attestation, so no split record arises.
	fail := completedBy(t, waitRoot, claim.RoleTester, "test-r", "r", "fail")
	fail.Generation, fail.HandoffRecord, fail.FailedTasks = gen, "r-fails-a", []string{"a"}
	fail.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleTester).Entry.Entry
	mustTake(t, "r's tester failing a", completeRaw(t, rig.pool, rig.engine, "r-fails-a:failed:a", fail))
	tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
	if a, r := tasks["a"], tasks["r"]; a.State != record.TaskPassed || a.StepWait != record.StepWaitVerifying ||
		r.State != record.TaskRunning || r.StepWait != record.StepWaitVerifying {
		t.Fatalf("after r failed a: a = %+v, r = %+v; want a held passed and each waiting for the verifying", a, r)
	}
	return rig, gen
}

// closeFromVerifying closes the issue the rig stands in verifying, as a merge the walk stood in
// verifying closes (retroRig.closeOnChecks): the read of its checks, which finds no check and no
// child and opens the production check, the tester's pass of that check's first look, and the read
// after the pass. The issue then stands done, and the close leaves no task waiting.
func closeFromVerifying(t *testing.T, rig *waitRig, gen uint64) {
	t.Helper()
	read := func(after time.Duration) {
		rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: gen, ReadAt: rig.now.Add(after),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: waitRoot}}})
	}
	read(time.Second)
	check := productionCheck(t, rig.pool, waitRoot)
	if check == nil {
		t.Fatalf("%s has no production check after the read of its checks; its stored wait is %+v", waitRoot, rig.stored(waitRoot))
	}
	mustTake(t, "the pass of the production check's first look", rig.fact(intake.CheckReport{Issue: waitRoot, Look: 1,
		OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "the change works in production"}))
	read(2 * time.Second)
	if issue := rig.issue(waitRoot); issue.Phase != phase.Done {
		t.Fatalf("after the production check passed and its checks were read again the issue stands in %s; its stored wait is %+v",
			issue.Phase, rig.stored(waitRoot))
	}
	for id, task := range tasksOf(t, rig.pool, rig.engine, waitRoot) {
		if task.StepWait != record.StepWaitNone {
			t.Errorf("after the close task %s is %s waiting for %q, want no task waiting", id, task.State, task.StepWait)
		}
	}
}
