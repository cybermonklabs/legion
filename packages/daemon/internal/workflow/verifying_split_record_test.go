package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The split record main leaves (INFRA-3570): the issue's merging task m verifies, and main's
// unguarded settle rejoined r, a tester of a, which runs again. r fails a (returnAttested), so a
// runs again at its implementation and r waits for its attestation: the issue stands at
// implementing while its own state is verifying. Then a passes again at head-a. From there the
// issue must not stay where nothing reaches it: it stands in verifying, the read of its checks
// closes it, and the close leaves no task waiting.
//
// The fault it catches is the one review 11141's first must-change names: the settle holds r for
// the verifying, and the issue stands at r's phase, where no close, next change or tell reaches it
// and nothing ends the verifying that holds r.
func TestTheSplitRecordMainLeavesStillClosesFromVerifying(t *testing.T) {
	t.Parallel()
	rig, retroClaim, gen := walkedMergeBesideTasks(t, []planTask{
		{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		{id: "r", steps: []string{"tester"}, agents: []claim.Agent{"test-r"}, needs: []string{"a"}, state: record.TaskPassed, place: stepPlace(1)},
	}, []string{"r"}, record.PullRequest{State: record.PullRequestOpen, Issue: waitRoot, Repo: waitRepo, Number: 44,
		Branch: claim.IssueBranch(waitRoot) + ".a", Base: "main", HeadSHA: "head-a", Failing: []string{}})
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(t.Context(), tx, waitRoot, gen, "r", "head-r", map[string]string{"a": "head-a"})
	})
	mergeOwnPullRequest(rig)
	mustTake(t, "m's retro report", reportRetro(rig, retroClaim, gen))
	if issue := rig.issue(waitRoot); issue.OwnState != record.IssueVerifying || issue.Phase != phase.Verifying {
		t.Fatalf("after m's merge and its retro the issue stands in %s with own state %q, want verifying", issue.Phase, issue.OwnState)
	}

	// Main's rejoin of r while m verifies: r runs again at its step, its start taken.
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update plan_tasks set state = 'running', step_wait = ''
			where issue = $1 and generation = $2 and task = 'r'`, waitRoot, int64(gen))
		return err
	})
	seedRunAt(t, rig.pool, waitRoot, gen, record.StepPlace{Task: "r", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, waitRoot, "test-r"), record.RunEntry{Entry: 2}, stepClock, true)
	standAsRows(t, rig.pool, waitRoot)

	// r fails a: a runs again and r waits for its attestation, the split record.
	fail := completedBy(t, waitRoot, claim.RoleTester, "test-r", "r", "fail")
	fail.Generation, fail.HandoffRecord, fail.FailedTasks = gen, "r-fails-a", []string{"a"}
	fail.Entry = taskRoleRun(t, rig.pool, rig.engine, waitRoot, "r", claim.RoleTester).Entry.Entry
	mustTake(t, "r's tester failing a", completeRaw(t, rig.pool, rig.engine, "r-fails-a:failed:a", fail))
	tasks := tasksOf(t, rig.pool, rig.engine, waitRoot)
	if a, r := tasks["a"], tasks["r"]; a.State != record.TaskRunning || r.State != record.TaskRunning || r.StepWait != record.StepWaitAttestation {
		t.Fatalf("after r failed a: a = %+v, r = %+v; want a back at its implementation and r waiting for its attestation", a, r)
	}
	if issue := rig.issue(waitRoot); issue.Phase != phase.Implementing || issue.OwnState != record.IssueVerifying {
		t.Fatalf("after r failed a the issue stands in %s with own state %q, want the split: implementing, own state verifying",
			issue.Phase, issue.OwnState)
	}

	// a passes again at head-a.
	deliverStart(t, rig.pool, waitRoot, "a", claim.RoleImplementer)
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

	// The close, as a merge the walk stood in verifying closes (retroRig.closeOnChecks): the read of its checks,
	// which finds no check and no child and opens the production check, the tester's pass of that check's first
	// look, and the read after the pass.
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
