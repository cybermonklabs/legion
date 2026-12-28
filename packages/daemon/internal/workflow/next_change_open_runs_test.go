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

const openRunsDefect = "The retry never stops past its budget."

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

func seedTasksWaitingOnInputs(t *testing.T, rig *waitRig) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), `insert into plan_tasks
		select (jsonb_populate_record(null::plan_tasks, to_jsonb(m) || jsonb_build_object('task', w.task, 'merges', false, 'does_not_merge', true,
			'needs', jsonb_build_array(m.task), 'state', w.state, 'running_kind', w.kind, 'progress', jsonb_set(to_jsonb(m.progress), '{position}', to_jsonb(w.position)), 'step_wait', w.wait,
			'step_wait_since', w.since, 'branch', ''))).*
		from plan_tasks m, (values ('b', 'waiting', '', 0, '', null::timestamptz), ('c', 'passed', 'step', 1, 'attestation', $3::timestamptz))
			as w(task, state, kind, position, wait, since)
		where m.issue = $1 and m.generation = $2`, waitRoot, waitGeneration, rig.now); err != nil {
		t.Fatalf("seed the tasks of %s waiting on their inputs: %v", waitRoot, err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into retained_task_roles
		select (jsonb_populate_record(null::retained_task_roles, to_jsonb(s) || jsonb_build_object('task', w.task))).*
		from retained_task_roles s, (values ('b'), ('c')) as w(task)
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
