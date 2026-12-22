package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Tests of the guard of a next change (R22). With a reason recorded and the change's moment come
// (changeDue), the change a defect or a failed check asks for does not start while any run of its
// issue is open, of any generation (startChangeIfDue's read of the open runs): the retro beside the
// merge holds it here, and an older generation's run holds it in next_change_guard_test.go. A task
// that waits on its inputs, or whose start waits, holds no change, since it has no open run. When a
// run of an issue in verifying ends, the start of its next change is judged again (SettleFact,
// changeAfterRunEnds), so the change starts at the end of the last open run, the retro's report for
// one, with no other event.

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
// generation rises to 2 and the change carries the defect. The defect is a role's report_defect,
// which judges the close in verifying (waitNamesDefects, judgeCloseNoting) and so asks the start.
// Its controls: startChangeIfDue without its read of the open runs, which starts the change at the
// defect and ends the retro; and SettleFact without its second ask of startChangeIfDue after a
// run's end (changeAfterRunEnds), under which the change never starts at the report.
func TestADefectsNextChangeWaitsForTheOpenRetroBesideTheMerge(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		record func(t *testing.T, r *retroRig)
	}{
		{name: "a role's report_defect", record: func(t *testing.T, r *retroRig) {
			mustTake(t, "the retro agent's report_defect", r.apply("retro-defect", intake.DefectReport{Issue: key, Role: claim.RoleImplementer,
				By: claim.Token(treeRoleToken(t, key, claim.RoleImplementer)), Text: openRunsDefect, Head: headOne}))
		}},
		{name: "a read of the checks that fails", record: func(t *testing.T, r *retroRig) {
			r.readChecks("read-failing:"+key, key, 1, failing("c-after", "merge-42"))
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
// (derivedStanding: a running task would stand the issue in its step): b, which needs c too, waits
// at no act on its inputs, and c, which b needs and so does not merge by itself, passed its step and
// waits there for the attestation of its input (record.StepWaitAttestation). A task that merges by
// itself is never stored passed, so c is one b needs.
func seedTasksWaitingOnInputs(t *testing.T, rig *waitRig) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), `insert into plan_tasks
		select (jsonb_populate_record(null::plan_tasks, to_jsonb(m) || jsonb_build_object('task', w.task, 'merges', false,
			'needs', case when w.task = 'b' then jsonb_build_array(m.task, 'c') else jsonb_build_array(m.task) end,
			'state', w.state, 'running_kind', w.kind, 'position', w.position, 'step_wait', w.wait,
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

// A failed read of the checks ends its fact with the next change started, whether the issue's only
// open run is of an older generation or it has none. LEGION-208 merged into verifying at
// generation 3, with no merger's completion owed, and a read of its checks that fails records the
// failed check as a reason and judges the close (judgeCloseNoting), which asks the start
// (startChangeIfDue):
//   - with a run of generation 2 open, on a task the plan in force no longer holds, the fact's
//     settle ends that run, since its generation is over (SettleFact's core settle, run_end.go:191),
//     and judges the start again at that end (changeAfterRunEnds, run_end.go:194 and :630), so the
//     fact ends with the change started and no run open.
//   - with no run open, and the plan's other tasks waiting on their inputs (one at no act, one that
//     passed its step and waits for the attestation of its input), the reason starts the change at
//     once. Its control: a guard that also holds the change for a task that is not done, under
//     which it starts nothing at the read.
//
// It does not test the guard's read of the open runs (startChangeIfDue's OpenRuns,
// next_change.go:771-779). In the first case the guard holds the change at the read and the
// settle's second ask starts it; with the guard removed the read starts it, so the fact ends the
// same way, and nothing outside the fact can tell the two apart. The guard's hold for a run of an
// older generation is tested on the production check's path, where that run stays open through
// its fact (TestTheNextChangesGuardReadsEachConditionOnEveryPath, "a production check's fail, a
// run of an older generation is open"), and its hold for the retro beside the merge is tested by
// TestADefectsNextChangeWaitsForTheOpenRetroBesideTheMerge and
// TestARunStillOpenAnHourAfterTheMergeHoldsTheNextChange.
//
// Each ends with the next change at generation 4 and no run open.
func TestTheChangeStartsByTheEndOfTheFactWhenItsOnlyRunIsOlderOrItHasNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		seed func(t *testing.T, rig *waitRig)
	}{
		{name: "an open run of an older generation whose task the plan no longer holds", seed: seedGoneTasksRun},
		{name: "no open run, the other tasks waiting on their inputs", seed: seedTasksWaitingOnInputs},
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
			rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))
			rig.started(waitRoot, changeGeneration, 1)
			if open := openRunsNow(t, rig.pool, waitRoot); len(open) != 0 {
				t.Fatalf("the open runs of %s after the fact = %+v, want none", waitRoot, open)
			}
		})
	}
}
