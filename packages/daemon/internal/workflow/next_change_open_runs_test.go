package workflow

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The tests of the guard of a next change (INFRA-3570 row 6, R22): the next change a defect starts
// starts exactly when no run of its issue is open, of any generation, and only then
// (startChangeIfDue). A task that waits on its inputs, or whose start waits, holds no change, since
// it has no open run. When a run of an issue in verifying ends, the start of its next change is
// judged again (SettleFact, changeAfterRunEnds), so the change starts at the end of the last open
// run with no other event.

// openRunsDefect is the text of the defect these tests record.
const openRunsDefect = "The retry never stops past its budget."

// openRunsNow is each open run of key as the store holds it (record.Store.OpenRuns), of every
// generation.
func openRunsNow(t *testing.T, pool *pgxpool.Pool, key string) []record.Run {
	t.Helper()
	var runs []record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		runs, err = record.NewStore().OpenRuns(t.Context(), tx, []string{key})
		return err
	})
	return runs
}

// defectCarry is the number of key's open defects that no change carries, and the highest
// generation that carries one of its open defects (0 for none).
func defectCarry(t *testing.T, pool *pgxpool.Pool, key string) (int, uint64) {
	t.Helper()
	var uncarried int
	var carried int64
	if err := pool.QueryRow(t.Context(), `select count(*) filter (where carried_by is null), coalesce(max(carried_by), 0) from defects
		where issue = $1 and withdrawn_at is null and merged_at is null`, key).Scan(&uncarried, &carried); err != nil {
		t.Fatalf("read the defects of %s: %v", key, err)
	}
	return uncarried, uint64(carried)
}

// verifyingBesideItsRetro is LEGION-208 merged into verifying at generation 1 while the retro beside
// its merge runs: its merger's completion taken, so no completion is owed, and its checks read once,
// passing, so the moment of a next change has come (changeDue). The merge ends the merger's run, and
// the retro's run is the one run of the issue still open.
func verifyingBesideItsRetro(t *testing.T, key string) *retroRig {
	t.Helper()
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/" + key, Base: "main", HeadSHA: headOne, Failing: []string{}})
	r.runTo(t, key, phase.Merging)
	r.apply("merged-42", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: headOne, MergedAt: retroOpened})
	issueStandsIn(t, r.pool, key, phase.Verifying)
	mustTake(t, "the merger's completion in verifying", r.apply("merger-completes", intake.HandoffComplete{Issue: key, Role: claim.RoleMerger,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleMerger)), Generation: 1, Summary: "merged", Commit: headOne}))
	if got := issueRecord(t, r.pool, key); got.MergerCompletionOwed {
		t.Fatalf("%s after its merger's completion still owes it", key)
	}
	r.readChecks("read:"+key, key, 1, passing("c-after", "merge-42"))
	issueStandsIn(t, r.pool, key, phase.Verifying)
	return r
}

// A defect recorded while LEGION-208 verifies beside its retro starts no next change: the retro's
// run is open. Its generation stays 1, the retro's run stays open, and the defect stays open and
// carried by no change. The retro's report then ends that run, through the path production takes
// (retroReported, whose end the fact's settle writes), and the next change starts at that end: the
// generation rises to 2 and the change carries the defect. The defect is recorded by the workflow
// core's record_defect (Engine.RecordDefect) and by a role's report_defect, which reaches the same
// door. Its controls: startChangeIfDue without its read of the open runs, which starts the change
// at the defect and ends the retro; and SettleFact without its second ask of startChangeIfDue after
// a run's end (changeAfterRunEnds), under which the change never starts at the report.
func TestADefectsNextChangeWaitsForTheOpenRetroBesideTheMerge(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		record func(t *testing.T, r *retroRig)
	}{
		{name: "the workflow core's record_defect", record: func(t *testing.T, r *retroRig) {
			applyInTx(t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := r.engine.store.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				return r.engine.RecordDefect(ctx, tx, *issue, "", record.TaskPlace{}, claim.RoleTester, headOne, openRunsDefect)
			})
		}},
		{name: "a role's report_defect", record: func(t *testing.T, r *retroRig) {
			mustTake(t, "the retro agent's report_defect", r.apply("retro-defect", intake.DefectReport{Issue: key, Role: claim.RoleImplementer,
				By: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)), Text: openRunsDefect, Head: headOne}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := verifyingBesideItsRetro(t, key)
			open := openRunsNow(t, r.pool, key)
			if len(open) != 1 || open[0].Ref.Kind() != record.PlaceRetro {
				t.Fatalf("the open runs of %s in verifying = %+v, want the run of the retro beside the merge alone", key, open)
			}
			retro := open[0].Ref

			tc.record(t, r)
			got := issueRecord(t, r.pool, key)
			if got.Phase != phase.Verifying || got.Generation != 1 || got.NextChange != 0 {
				t.Fatalf("%s after the defect stands in %s at generation %d with next change %d; want verifying at generation 1 with no next change, the retro's run open",
					key, got.Phase, got.Generation, got.NextChange)
			}
			if now := openRunsNow(t, r.pool, key); len(now) != 1 || now[0].Ref != retro {
				t.Fatalf("the open runs of %s after the defect = %+v, want the retro's run %+v still open", key, now, retro)
			}
			if uncarried, carried := defectCarry(t, r.pool, key); uncarried != 1 || carried != 0 {
				t.Fatalf("the defects of %s after the defect: %d carried by no change, newest carry %d; want the defect open and carried by none",
					key, uncarried, carried)
			}

			mustTake(t, "the retro's report", r.report(t, key, 1))
			got = issueRecord(t, r.pool, key)
			if got.Generation != 2 || got.NextChange != 2 {
				t.Fatalf("%s after the retro's report stands at generation %d with next change %d; want the next change, generation 2, started at the end of the retro's run",
					key, got.Generation, got.NextChange)
			}
			if uncarried, carried := defectCarry(t, r.pool, key); uncarried != 0 || carried != 2 {
				t.Fatalf("the defects of %s after the change started: %d carried by no change, newest carry %d; want the defect carried by generation 2",
					key, uncarried, carried)
			}
		})
	}
}

// seedGoneTasksRun opens a run of LEGION-208's generation 2, the generation before its current one,
// on task gone, which the plan in force no longer holds: generation 2's plan, task gone with one
// implementer step, and that step's run started and left open.
func seedGoneTasksRun(t *testing.T, rig *waitRig) {
	t.Helper()
	const gone, generation = "gone", waitGeneration - 1
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{{Issue: waitRoot, Generation: generation, Task: gone, Position: 1,
		Role: string(claim.RoleImplementer), Type: plan.BuiltinRoles()[string(claim.RoleImplementer)].Type}})
	version := record.PlanVersion{Issue: waitRoot, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, waitRoot, claim.RoleArchitect)), GivenAt: rig.now}
	task := record.PlanTask{Issue: waitRoot, Generation: generation, Task: gone, PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, version, []record.PlanTask{task}, steps)
	})
	seedRunAt(t, rig.pool, waitRoot, generation, record.StepPlace{Task: gone, Kind: record.PlaceStep, Place: 1},
		claim.Token(treeRoleToken(t, waitRoot, claim.RoleImplementer)), record.RunEntry{}, rig.now, true)
	if open := openRunsNow(t, rig.pool, waitRoot); len(open) != 1 || open[0].Ref.Generation() != generation {
		t.Fatalf("the open runs of %s after the seed = %+v, want the one run of generation %d", waitRoot, open, generation)
	}
}

// seedTasksWaitingOnInputs adds to LEGION-208's plan in force two tasks beside the one that merged,
// each needing it and with no run, in the states an issue in verifying keeps over its tasks
// (derivedStanding: a running task would stand the issue in its step): b waits at no act on its
// input, and c passed its step and waits there for the attestation of its input
// (record.StepWaitAttestation), the wait a task that implements nothing declares on its inputs.
func seedTasksWaitingOnInputs(t *testing.T, rig *waitRig) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), `insert into plan_tasks
		select (jsonb_populate_record(null::plan_tasks, to_jsonb(m) || jsonb_build_object('task', w.task, 'merges', false,
			'needs', jsonb_build_array(m.task), 'state', w.state, 'running_kind', w.kind, 'position', w.position, 'step_wait', w.wait,
			'step_wait_since', w.since, 'branch', ''))).*
		from plan_tasks m, (values ('b', 'waiting', '', 0, '', null::timestamptz), ('c', 'passed', 'step', 1, 'attestation', $3::timestamptz))
			as w(task, state, kind, position, wait, since)
		where m.issue = $1 and m.generation = $2`, waitRoot, waitGeneration, rig.now); err != nil {
		t.Fatalf("seed the tasks of %s waiting on their inputs: %v", waitRoot, err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into plan_steps
		select (jsonb_populate_record(null::plan_steps, to_jsonb(s) || jsonb_build_object('task', w.task))).*
		from plan_steps s, (values ('b'), ('c')) as w(task)
		where s.issue = $1 and s.generation = $2`, waitRoot, waitGeneration); err != nil {
		t.Fatalf("seed the steps of %s's tasks waiting on their inputs: %v", waitRoot, err)
	}
	var waiting int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from plan_tasks where issue = $1 and generation = $2 and state <> 'done'`,
		waitRoot, waitGeneration).Scan(&waiting); err != nil || waiting != 2 {
		t.Fatalf("the tasks of %s not done after the seed = %d (error %v), want b and c", waitRoot, waiting, err)
	}
	if open := openRunsNow(t, rig.pool, waitRoot); len(open) != 0 {
		t.Fatalf("the open runs of %s after the seed = %+v, want none", waitRoot, open)
	}
}

// The guard reads every open run of the issue, of every generation, and no task. LEGION-208 merged
// into verifying at generation 3, with no merger's completion owed and its checks read, passing,
// and the workflow core records a defect (Engine.RecordDefect) in a fact of its own:
//   - with a run of generation 2 open, on a task the plan in force no longer holds, the defect
//     starts no change; the fact's settle then ends that run (its generation is over) and the start
//     judged again at that end (changeAfterRunEnds) starts the change. Its control: a guard that
//     reads only the runs of the current generation, under which the change starts at the defect.
//   - with no run open, and the plan's other tasks waiting on their inputs (one at no act, one that
//     passed its step and waits for the attestation of its input), the defect starts the change at
//     once. Its control: a guard that also holds the change for a task that is not done, under
//     which it starts nothing at the defect.
//
// Each ends with the next change at generation 4 and no run open.
func TestANextChangeWaitsForAnOpenRunOfAnyGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		seed  func(t *testing.T, rig *waitRig)
		holds bool
	}{
		{name: "an open run of an older generation whose task the plan no longer holds", seed: seedGoneTasksRun, holds: true},
		{name: "no open run, the other tasks waiting on their inputs", seed: seedTasksWaitingOnInputs, holds: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
			rig.stands(waitRoot, phase.Verifying, "testing")
			if got := rig.issue(waitRoot); got.MergerCompletionOwed {
				t.Fatalf("%s after its merge owes its merger's completion, want none owed", waitRoot)
			}
			if open := openRunsNow(t, rig.pool, waitRoot); len(open) != 0 {
				t.Fatalf("the open runs of %s in verifying = %+v, want none: the merge ends the merger's run", waitRoot, open)
			}
			tc.seed(t, rig)

			var atDefect record.Issue
			factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := rig.engine.store.Issue(ctx, tx, waitRoot)
				if err != nil {
					return err
				}
				if err := rig.engine.RecordDefect(ctx, tx, *issue, "", record.TaskPlace{}, claim.RoleTester, headOne, openRunsDefect); err != nil {
					return err
				}
				at, err := rig.engine.store.Issue(ctx, tx, waitRoot)
				if at != nil {
					atDefect = *at
				}
				return err
			})
			if held := atDefect.Generation == waitGeneration && atDefect.NextChange == 0; held != tc.holds {
				t.Fatalf("%s at the defect stands at generation %d with next change %d: held %t, want held %t", waitRoot, atDefect.Generation,
					atDefect.NextChange, held, tc.holds)
			}
			rig.started(waitRoot, changeGeneration, 1)
			if open := openRunsNow(t, rig.pool, waitRoot); len(open) != 0 {
				t.Fatalf("the open runs of %s after the fact = %+v, want none", waitRoot, open)
			}
		})
	}
}

// The next change of a defect starts in any phase of its issue once no run of it is open
// (INFRA-3570 row 6; LEGION's decision of 21:34Z, the Lean copy's Rows/ChangeStart.lean). LEGION-208
// stands in testing and never entered verifying, on a plan of two tasks: f, `tester`, which needs
// nothing and implements nothing, at its tester with the run of that step open, its own pull
// request #42 at head on the issue's branch; and d, `implementer`, the task that merges, which needs
// f and waits at no act. A CI settlement of head that fails unit raises the core's head_failed{ci}
// for f (Engine.ciFailedAt). f reads no task that implements, so every input it reads is on main:
// the core records one defect, cancels f and ends f's run failed. No run of the issue is then open,
// and the next change starts in that fact: the generation rises by 1, and the change carries the
// defect. Its control: startChangeIfDue with its test of verifying back, under which the defect
// waits and the issue stays at its generation.
func TestADefectsNextChangeStartsBeforeAnyMergeOnceNoRunIsOpen(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	roles := plan.BuiltinRoles()
	version := record.PlanVersion{Issue: key, Generation: root.Generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	tasks := []record.PlanTask{
		{Issue: key, Generation: root.Generation, Task: "d", PlanVersion: 1, BlockText: "Do d.", Needs: []string{"f"}, State: record.TaskWaiting},
		{Issue: key, Generation: root.Generation, Task: "f", PlanVersion: 1, BlockText: "Do f.", State: record.TaskRunning, Place: stepPlace(1)},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: root.Generation, Task: "d", Position: 1, Role: string(claim.RoleImplementer),
			Type: roles[string(claim.RoleImplementer)].Type, Agent: "implementer"},
		{Issue: key, Generation: root.Generation, Task: "f", Position: 1, Role: string(claim.RoleTester),
			Type: roles[string(claim.RoleTester)].Type, Agent: "tester"},
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, version, tasks, steps)
	})
	standAsRows(t, pool, key)
	seedTaskBranch(t, pool, key, "d", "legion/LEGION-208.d")
	seedTaskBranch(t, pool, key, "f", claim.IssueBranch(key))
	// The head is a full commit id: the defect names it (record_defect's carrier, reviewround.IsHead).
	head := retroHead(42)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(key), HeadSHA: head, Failing: []string{}})
	fTester := record.StepPlace{Task: "f", Kind: record.PlaceStep, Place: 1}
	seedRunAt(t, pool, key, root.Generation, fTester, agentClaim(t, key, "tester"), record.RunEntry{Entry: 1}, stepClock, true)
	hfRunOpen(t, pool, engine, fTester)
	if got := issueRecord(t, pool, key); got.Phase == phase.Verifying || got.MergerCompletionOwed {
		t.Fatalf("%s before the settlement stands in %s, merger's completion owed %t; want it outside verifying, never merged into it",
			key, got.Phase, got.MergerCompletionOwed)
	}

	hfApplied(t, "the failed settlement of head", applyFacts(t, pool, engine)("settled-head-1", settledAt(head, 1, "unit")))
	// The cancellation commits as the outbox's task_cancel row commits it once the archival tag
	// reaches the head (daemon's cancelTask, under the facts' settle): the task cancelled, whose run
	// that settle then ends.
	rows := issueOutboxOf(t, pool, key, string(record.OutboxKindTaskCancel))
	if len(rows) != 1 {
		t.Fatalf("the task_cancel rows of %s after the settlement = %d, want one: the core cancels f", key, len(rows))
	}
	var queued record.TaskCancel
	if err := json.Unmarshal(rows[0].payload, &queued); err != nil {
		t.Fatalf("decode the task_cancel row of %s: %v", key, err)
	}
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().CancelTask(ctx, tx, record.TaskDisposition{Issue: key, Generation: queued.Generation, Task: queued.Task,
			WorkID: queued.WorkID, Repository: queued.Repository, Head: queued.Head, Tag: record.ArchivalTag(queued.WorkID, queued.Head),
			Reason: queued.Reason, CancelledAt: stepClock})
		return err
	})
	if open := openRunsNow(t, pool, key); len(open) != 0 {
		t.Fatalf("the open runs of %s after the cancel = %+v, want none: its commit's settle ends f's run", key, open)
	}
	if got := issueRecord(t, pool, key); got.Generation != root.Generation+1 || got.NextChange != root.Generation+1 {
		t.Fatalf("%s after the cancel stands in %s at generation %d with next change %d; want the next change, generation %d",
			key, got.Phase, got.Generation, got.NextChange, root.Generation+1)
	}
	if uncarried, carried := defectCarry(t, pool, key); uncarried != 0 || carried != root.Generation+1 {
		t.Fatalf("the defects of %s after the cancel: %d carried by no change, newest carry %d; want the cancel's defect carried by generation %d",
			key, uncarried, carried, root.Generation+1)
	}
}

// No next change starts for an issue out of the workflow (INFRA-3570 R22, the proved ChangeGuard's
// outOfWorkflow, which is !InWorkflow): one whose status a person or the controller parks or closes
// with (record.OutOfWorkflow), or one that stands done. LEGION-208, with no run open, records a
// defect through the workflow core's door (Engine.RecordDefect), which asks the start outside
// verifying; the issue keeps its generation, no change opens, and the defect stays open and carried
// by none. Its controls: a gate on the status alone, under which the issue that stands done with a
// status of the workflow starts a change; and no gate at all, under which the parked issue does too.
func TestNoNextChangeStartsForAnIssueOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		status string
	}{
		{name: "it stands done with a status of the workflow", at: phase.Done, status: "in_progress"},
		{name: "a person parked it in backlog", at: phase.Admitted, status: "backlog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			seedAt(t, rig.pool, record.Issue{Key: waitRoot, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot,
				Project: "LEGION", Title: "root", Phase: tc.at, Generation: waitGeneration, Status: tc.status, DispatchStatus: tc.status,
				Rank: "U", LastDispatchSeq: 1}, tc.at)
			seedTreeLifecycle(t, rig.pool, waitRoot)
			if open := openRunsNow(t, rig.pool, waitRoot); len(open) != 0 {
				t.Fatalf("the open runs of %s = %+v, want none: only the gate can hold the change", waitRoot, open)
			}
			factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := rig.engine.store.Issue(ctx, tx, waitRoot)
				if err != nil {
					return err
				}
				return rig.engine.RecordDefect(ctx, tx, *issue, "", record.TaskPlace{}, claim.RoleTester, headOne, openRunsDefect)
			})
			rig.noChange(waitRoot, waitGeneration)
			if uncarried, carried := defectCarry(t, rig.pool, waitRoot); uncarried != 1 || carried != 0 {
				t.Fatalf("the defects of %s: %d carried by no change, newest carry %d; want the defect open and carried by none",
					waitRoot, uncarried, carried)
			}
		})
	}
}
