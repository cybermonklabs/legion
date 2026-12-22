package workflow

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func pullRequestRows(t *testing.T, pool *pgxpool.Pool, number int) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(t.Context(), `select count(*) from pull_requests where number = $1`, number).Scan(&rows); err != nil {
		t.Fatalf("count the rows of pull request #%d: %v", number, err)
	}
	return rows
}

// workTask is task b of the plans of these tests, the work it holds and where it stands.
type workTask struct {
	state record.TaskState
	place record.TaskPlace
	// branch is b's own branch, "" for none.
	branch string
	// pr is the state of b's pull request #2 on its branch, "" for none.
	pr record.PullRequestState
	// run is an ended run of b's step 1.
	run bool
	// stop is the owner's stop of b before the version.
	stop bool
}

const workBranch = "legion/LEGION-208.b"

// seedWork writes the root of these tests: task a runs its tester's step on its own branch, z, the
// task that merges, waits on a and b, the root's open pull request #42 stands on the issue's own
// branch (stepRoot), and b is as task says.
func seedWork(t *testing.T, task workTask) (*pgxpool.Pool, *Engine, record.Issue, func(string, intake.Fact) intake.Result) {
	t.Helper()
	newPool := migratedPool
	if task.state == record.TaskPassed {
		newPool = attestationPool
	}
	pool := newPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	if task.state == record.TaskPassed {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().MarkRunStarted(t.Context(), tx, root.Key, root.Generation, root.Key, stepClock, true)
		})
	}
	tasks := []planTask{
		{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
		{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: task.state, place: task.place},
		{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting},
	}
	legacy := task.branch == "" && task.place.Started()
	if legacy {
		tasks[0], tasks[1] = tasks[1], tasks[0]
	}
	seedTasks(t, pool, root.Key, root.Generation, tasks...)
	if task.branch != "" {
		giveTaskBranch(t, pool, root.Key, root.Generation, "b")
		assertTaskBranch(t, pool, root.Key, "b", task.branch)
	} else if legacy {
		// Reproduce the old release's started task b, whose row did not name its issue branch.
		assertTaskBranch(t, pool, root.Key, "b", claim.IssueBranch(root.Key))
		execSQL(t, pool, `update plan_tasks set branch = '' where issue = $1 and generation = $2 and task = 'b'`, root.Key, int64(root.Generation))
	}
	if task.pr != "" {
		seedPR(t, pool, record.PullRequest{State: task.pr, Issue: root.Key, Repo: "sjawhar/legion", Number: 2,
			Branch: task.branch, Base: "main", HeadSHA: "head-b", Failing: []string{}})
	}
	if task.run {
		seedRun(t, pool, root.Key, root.Generation, "b", 1, claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), false)
	}
	apply := applyFacts(t, pool, engine)
	if task.stop {
		mustTake(t, "the owner's stop of b", apply("stop-b", ownersStop(t, root, "b")))
		if b := tasksOf(t, pool, engine, root.Key)["b"]; b.State != record.TaskStopped {
			t.Fatalf("premise: b after its owner's stop = %+v, want it stopped", b)
		}
	}
	return pool, engine, root, apply
}

// assertRefusedKeepingWork fails unless result is exactly want, and the plan, its versions, the
// outbox and the rows of pull requests #2 and #42 stand as they stood before.
func assertRefusedKeepingWork(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue, id string, apply func(string, intake.Fact) intake.Result,
	version intake.PlanGiven, want *intake.Refusal) {
	t.Helper()
	before := planStandingOf(t, pool, engine, root.Key, root.Generation)
	rows := map[int]int{2: pullRequestRows(t, pool, 2), 42: pullRequestRows(t, pool, 42)}
	assertPlanRefusal(t, pool, engine, root.Key, root.Generation, id, apply(id, version), want, before)
	for number, held := range rows {
		if now := pullRequestRows(t, pool, number); now != held {
			t.Fatalf("the record holds %d rows of pull request #%d after the refused version, want the %d it held", now, number, held)
		}
	}
}

// A later version that removes a task with implementation work is refused whatever the task's
// state, and the plan, the task, its rows and its pull request stay as they were. Work is b's own
// branch, a pull request in any state (#42 on the issue's branch where b started with no branch on
// its row, as a task of the release before did), or a run of it, which the boot opens for a
// running step that has none. The fault it catches is a version that removes a waiting or stopped
// task's work by its state alone, and a running task's refusal that sends its owner to stop_task
// and then to the removal (its control: compareVersion without the work check, under which every
// case but the last fails). The last case is the control of a refusal too broad: b never started
// and holds no work, and version 2 removes it.
func TestAVersionThatRemovesATaskWithImplementationWorkIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		task workTask
		// work is what the refusal names, nil where version 2 is taken.
		work []string
	}{
		{"waiting, with its branch and its open pull request", workTask{state: record.TaskWaiting, branch: workBranch, pr: record.PullRequestOpen},
			[]string{"the branch " + workBranch, "pull request #2"}},
		{"stopped at its step, with its branch, its open pull request at head-b and a run of its step", workTask{state: record.TaskStopped,
			place: stepPlace(1), branch: workBranch, pr: record.PullRequestOpen, run: true},
			[]string{"the branch " + workBranch, "pull request #2", "a run of step 1"}},
		{"passed, then stopped by its owner, with its branch and its open pull request", workTask{state: record.TaskPassed, place: stepPlace(1),
			branch: workBranch, pr: record.PullRequestOpen, stop: true}, []string{"the branch " + workBranch, "pull request #2"}},
		{"running at its step, with its branch and its open pull request", workTask{state: record.TaskRunning, place: stepPlace(1), branch: workBranch,
			pr: record.PullRequestOpen}, []string{"the branch " + workBranch, "pull request #2", "a run of step 1"}},
		{"stopped, with its branch and its closed pull request", workTask{state: record.TaskStopped, place: stepPlace(1), branch: workBranch,
			pr: record.PullRequestClosed}, []string{"the branch " + workBranch, "pull request #2"}},
		{"stopped, with its branch alone", workTask{state: record.TaskStopped, place: stepPlace(1), branch: workBranch},
			[]string{"the branch " + workBranch}},
		{"waiting with no branch, after a run of its step", workTask{state: record.TaskWaiting, run: true}, []string{"a run of step 1"}},
		{"stopped with no branch, with the pull request on the issue's branch", workTask{state: record.TaskStopped, place: stepPlace(1)},
			[]string{"pull request #42"}},
		{"never started, with no work", workTask{state: record.TaskWaiting}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root, apply := seedWork(t, tc.task)
			id := planID(root.Key, root.Generation, 2)
			version := laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "a", "", []string{"tester:a"}), keyed(t, "z", "", []string{"reviewer:z"}, "a"))
			if tc.work == nil {
				mustTake(t, "version 2", apply(id, version))
				if tasks := tasksOf(t, pool, engine, root.Key); len(tasks) != 2 || tasks["a"].Task != "a" || tasks["z"].Task != "z" {
					t.Fatalf("the tasks of %s after version 2 removed b = %+v, want a and z", root.Key, tasks)
				}
				return
			}
			assertRefusedKeepingWork(t, pool, engine, root, id, apply, version, intake.PlanRefused([]plan.Refusal{intake.TaskWorkRemoved("b", tc.work)}))
		})
	}
}

// A version that keeps a stopped task with implementation work and changes only its steps is taken:
// the task starts again at its first step on its own branch, and its work stays. b, stopped at its
// implementer's step with its branch, its open pull request #2 at head-b and a run of the step, is
// given a review step after it: it runs again at step 1 on legion/LEGION-208.b, holds both steps,
// and #2's row and b's run stand, with no close queued. It is the control of the refusal above: a
// refusal that took in every change of such a task, not only its removal, fails here.
func TestAVersionThatChangesTheStepsOfAStoppedTaskWithWorkIsTaken(t *testing.T) {
	t.Parallel()
	pool, engine, root, apply := seedWork(t, workTask{state: record.TaskStopped, place: stepPlace(1), branch: workBranch,
		pr: record.PullRequestOpen, run: true})
	// ran is b's seeded run, its row whole as the record holds it: the restart opens a run of its
	// own, so only this row can show that the version kept the run it found.
	const runRow = `select row(generation, kind, place, starts, claim, started_at, run)::text from step_starts
		where issue = $1 and task = 'b' order by generation, kind, place, starts limit 1`
	var ran string
	if err := pool.QueryRow(t.Context(), runRow, root.Key).Scan(&ran); err != nil {
		t.Fatalf("premise: read b's seeded run: %v", err)
	}
	mustTake(t, "version 2", apply(planID(root.Key, root.Generation, 2), laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"tester:a"}), keyed(t, "b", "", []string{"implementer:b", "reviewer:rb"}),
		keyed(t, "z", "", []string{"reviewer:z"}, "a", "b"))))
	b := tasksOf(t, pool, engine, root.Key)["b"]
	if b.State != record.TaskRunning || b.Place != stepPlace(1) || b.Branch != workBranch {
		t.Fatalf("b after version 2 = %+v, want it running again at step 1 on %s", b, workBranch)
	}
	if got := stepWords(t, pool, engine, root.Key, "b"); !slices.Equal(got, []string{"implementer:b", "reviewer:rb"}) {
		t.Fatalf("b's steps after version 2 = %v, want [implementer:b reviewer:rb]", got)
	}
	if rows := pullRequestRows(t, pool, 2); rows != 1 {
		t.Fatalf("the record holds %d rows of b's pull request #2 after version 2, want its one", rows)
	}
	if closes := pullRequestCloses(t, pool); len(closes) != 0 {
		t.Fatalf("version 2 queued the closes %+v, want none", closes)
	}
	var kept int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts
		where issue = $1 and task = 'b' and row(generation, kind, place, starts, claim, started_at, run)::text = $2`, root.Key, ran).Scan(&kept); err != nil || kept != 1 {
		t.Fatalf("the record holds %d rows of b's seeded run %s after version 2 (%v), want it kept as it was", kept, ran, err)
	}
}

// A run of a task that an earlier release removed is no work of the task a later version gave
// again under the same id. b ran its step 1 at version 1; a release before this one took version
// 2, which removed b, and version 3, which gave b again, waiting with no work; version 4 removes
// it and is taken. The fault it catches is the earlier b's run read as the work of the b version 3
// added (its control: issueWork.of without the version that added the task, under which version 4
// is refused naming the run of step 1).
func TestARunOfATaskAnEarlierReleaseRemovedIsNoWorkOfTheTaskGivenAgain(t *testing.T) {
	t.Parallel()
	pool, engine, root, apply := seedWork(t, workTask{state: record.TaskStopped, place: stepPlace(1), run: true})
	architect := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		stored, err := records.Plan(ctx, tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		if err := records.DeleteTasks(ctx, tx, root.Key, root.Generation, []string{"b"}); err != nil {
			return err
		}
		oldA, _ := stored.TaskOf("a")
		a := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: oldA.PlanVersion, BlockText: oldA.BlockText, State: record.TaskWaiting}
		b, _ := stored.TaskOf("b")
		z, _ := stored.TaskOf("z")
		version := func(n int, added ...string) record.PlanVersion {
			return record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: n, ArtifactID: "plan-artifact",
				Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: stepClock, Added: added}
		}
		z.Needs = []string{"a"}
		steps := slices.Concat(stored.Steps["a"], stored.Steps["z"])
		if err := records.PutPlan(ctx, tx, version(2), []record.PlanTask{a, z}, steps); err != nil {
			return err
		}
		again := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "b", PlanVersion: 3, BlockText: b.BlockText, State: record.TaskWaiting}
		z.Needs = []string{"a", "b"}
		return records.PutPlan(ctx, tx, version(3, "b"), []record.PlanTask{a, again, z}, slices.Concat(steps, stored.Steps["b"]))
	})
	standAsRows(t, pool, root.Key)

	mustTake(t, "version 4", apply(planID(root.Key, root.Generation, 4), laterVersion(t, root.Key, root.Generation, 4,
		keyed(t, "a", "", []string{"tester:a"}), keyed(t, "z", "", []string{"reviewer:z"}, "a"))))
	if tasks := tasksOf(t, pool, engine, root.Key); len(tasks) != 2 || tasks["a"].Task != "a" || tasks["z"].Task != "z" {
		t.Fatalf("the tasks of %s after version 4 removed b = %+v, want a and z", root.Key, tasks)
	}
}

// Work that an earlier run of the issue left is work of the task that runs under the same id in the
// run re-admission opened. At generation 1 task b ran its implementer's step on its own branch
// legion/LEGION-208.b, with its pull request #2 open there, and stopped; a re-admission opened
// generation 2. GitHub keeps that branch and its commits, the clear keeps an open pull request, and
// b's next start takes the same branch name, whose head the branch keeps. A version at generation 2
// that leaves b out is refused, naming that work: after the first step, which carried the plan from
// its start (record.Store.CarryPlan without carried), so b waits there with no branch, no pull
// request read as its own and no run of this generation; and before it, as the generation's first
// plan, which the first step would take in place of the plan it carries (ownersPlanForFirstStep).
// Where the issue merged after that run, b's work merged, #2 is closed, and each version is taken,
// also where b's retro started after the merge: a retro makes no commit, and a parent held before
// its merge starts its retro once the merge is made. Where the start of b's step run is not recorded,
// as on a run the store's step_runs migration left with none, the run's work is kept, and the
// version is refused, merge or not.
//
// The faults it catches are a work check that reads the task's own generation alone (its control:
// issueWork.of without the runs of earlier generations, and compareVersion taking a first plan with
// no check, under which both unmerged cases are taken), a retro counted as work (its control:
// issueWork.of counting runs of every place, under which the retro cases are refused), and a run
// with no recorded start read as merged (its control: unmerged reading a zero start as before the
// merge, under which the unknown-start case is taken). The merged cases are the control of a
// refusal too broad: a run whose work merged is no work.
func TestAVersionThatRemovesATaskWithWorkFromAnEarlierRunIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		carried, merged bool
		// retro is how long after the merge b's retro started, none where zero.
		retro time.Duration
		// unknownStart is a step run of b whose start the record does not hold.
		unknownStart bool
	}{
		{name: "a later version after the first step carried the plan", carried: true},
		{name: "a later version after the first step carried the plan, the earlier run's work merged", carried: true, merged: true},
		{name: "a later version after the first step carried the plan, merged, its retro after the merge", carried: true, merged: true, retro: time.Hour},
		{name: "a later version after the first step carried the plan, merged, its step run's start not recorded", carried: true, merged: true, unknownStart: true},
		{name: "the generation's first plan, before its first step"},
		{name: "the generation's first plan, before its first step, the earlier run's work merged", merged: true},
		{name: "the generation's first plan, before its first step, merged, its retro after the merge", merged: true, retro: time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Testing)
			first, next := root.Generation, root.Generation+1
			seedTasks(t, pool, root.Key, first,
				planTask{id: "a", steps: []string{"tester:a"}, agents: []claim.Agent{"test-a"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskStopped, place: stepPlace(1)},
				planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			assertTaskBranch(t, pool, root.Key, "b", workBranch)
			pr := record.PullRequestOpen
			if tc.merged {
				pr = record.PullRequestClosed
			}
			seedPR(t, pool, record.PullRequest{State: pr, Issue: root.Key, Repo: "sjawhar/legion", Number: 2,
				Branch: workBranch, Base: "main", HeadSHA: "head-b", Failing: []string{}})
			implementer := claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer))
			if tc.unknownStart {
				seedRunAt(t, pool, root.Key, first, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 1}, implementer, record.RunEntry{}, time.Time{}, false)
			} else {
				seedRun(t, pool, root.Key, first, "b", 1, implementer, false)
			}
			mergedAt := stepClock.Add(time.Hour)
			if tc.merged {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, root.Key, record.Merge{Number: 42, Head: "head-42",
						SHA: "merge-42", Base: "main", Repo: "sjawhar/legion", MergedAt: mergedAt})
					return err
				})
			}
			if tc.retro != 0 {
				seedRunAt(t, pool, root.Key, first, record.StepPlace{Task: "b", Kind: record.PlaceRetro}, implementer, record.RunEntry{}, mergedAt.Add(tc.retro), false)
			}
			if tc.carried {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().CarryPlan(t.Context(), tx, root.Key, first, next, false)
				})
				execSQL(t, pool, `update issues set generation = $2 where key = $1`, root.Key, int64(next))
			} else {
				execSQL(t, pool, `update issues set generation = $2, phase = 'admitted' where key = $1`, root.Key, int64(next))
			}
			apply := applyFacts(t, pool, engine)
			id := planID(root.Key, next, 2)
			version := laterVersion(t, root.Key, next, 2, keyed(t, "a", "", []string{"tester:a"}), keyed(t, "z", "", []string{"reviewer:z"}, "a"))

			work := []string{"the branch " + workBranch, "pull request #2", fmt.Sprintf("a run of step 1 in generation %d", first)}
			switch {
			case tc.unknownStart:
				work = []string{"the branch " + workBranch, fmt.Sprintf("a run of step 1 in generation %d", first)}
			case tc.merged:
				mustTake(t, "version 2", apply(id, version))
				if tasks := tasksOf(t, pool, engine, root.Key); len(tasks) != 2 || tasks["a"].Task != "a" || tasks["z"].Task != "z" {
					t.Fatalf("the tasks of %s after version 2 left b out = %+v, want a and z", root.Key, tasks)
				}
				return
			}
			before := planStandingOf(t, pool, engine, root.Key, next)
			assertPlanRefusal(t, pool, engine, root.Key, next, id, apply(id, version), intake.PlanRefused([]plan.Refusal{intake.TaskWorkRemoved("b", work)}), before)
			if rows := pullRequestRows(t, pool, 2); rows != 1 {
				t.Fatalf("the record holds %d rows of b's pull request #2 after the refused version, want its one", rows)
			}
		})
	}
}

// A run's first plan, given before its first step where no owner gave the plan an earlier run
// held, takes the place of the project's default steps, whose task default takes the issue's
// branch at its start. At generation 1 the issue ran the default steps: default ran step 2 on
// legion/LEGION-208, where #42 is open. A re-admission opened generation 2, and the owner's first
// plan names only y: it leaves default out, and is refused naming that work. Where the issue merged
// after that run, the plan is taken, and so is a new issue's first plan, which no earlier run left
// work for. The fault it catches is a first plan judged only against an owner's earlier plan (its
// control: firstPlanRefusal answering nil where ownersPlanForFirstStep finds none, under which the
// unmerged case is taken).
func TestAFirstPlanThatLeavesOutTheDefaultTaskOfAnEarlierRunIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		earlier, merged bool
	}{
		{name: "the earlier run's work did not merge", earlier: true},
		{name: "the earlier run's work merged", earlier: true, merged: true},
		{name: "a new issue, with no earlier run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			gen := root.Generation
			if tc.earlier {
				seedDefaultPlan(t, pool, root.Key, gen)
				seedRun(t, pool, root.Key, gen, plan.DefaultTask, 2, claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), false)
				if tc.merged {
					seedRecord(t, pool, func(tx pgx.Tx) error {
						_, err := record.NewStore().PutMergeSnapshot(t.Context(), tx, root.Key, record.Merge{Number: 42, Head: "head-42",
							SHA: "merge-42", Base: "main", Repo: "sjawhar/legion", MergedAt: stepClock.Add(time.Hour)})
						return err
					})
				}
				gen++
				execSQL(t, pool, `update issues set generation = $2, phase = 'admitted' where key = $1`, root.Key, int64(gen))
			}
			apply := applyFacts(t, pool, engine)
			id := planID(root.Key, gen, 1)
			version := ownersPlan(t, root.Key, gen, 1, keyed(t, "y", "", []string{"implementer:y", "tester:y"}))
			if !tc.earlier || tc.merged {
				mustTake(t, "the owner's first plan", apply(id, version))
				return
			}
			before := planStandingOf(t, pool, engine, root.Key, gen)
			assertPlanRefusal(t, pool, engine, root.Key, gen, id, apply(id, version), intake.PlanRefused([]plan.Refusal{intake.TaskWorkRemoved(plan.DefaultTask,
				[]string{"the branch " + claim.IssueBranch(root.Key), "pull request #42", fmt.Sprintf("a run of step 2 in generation %d", gen-1)})}), before)
		})
	}
}

// The one task of a plan of one holds the issue's open pull request that an earlier run of the issue
// left: re-admitted, the first step carries the plan from its start, so x waits with no branch, and
// the open pull request #42 on the issue's branch is x's, since x takes that branch at its first
// start (record.StoredPlan.TaskOfBranch). A version that replaces x with y is refused, naming #42,
// and the plan stands as it stood. It pins that work an earlier run left is refused for a task that
// has not started in this run, where its removal would orphan the open pull request.
func TestAVersionThatReplacesAPlanOfOneTaskHoldingAnEarlierRunsPullRequestIsRefused(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Testing)
	first, next := root.Generation, root.Generation+1
	seedTasks(t, pool, root.Key, first, planTask{id: "x", steps: []string{"implementer:x"}, agents: []claim.Agent{"impl-x"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().CarryPlan(t.Context(), tx, root.Key, first, next, false)
	})
	execSQL(t, pool, `update issues set generation = $2 where key = $1`, root.Key, int64(next))
	apply := applyFacts(t, pool, engine)
	id := planID(root.Key, next, 2)
	before := planStandingOf(t, pool, engine, root.Key, next)
	assertPlanRefusal(t, pool, engine, root.Key, next, id, apply(id, laterVersion(t, root.Key, next, 2, keyed(t, "y", "", []string{"implementer:y", "tester:y"}))),
		intake.PlanRefused([]plan.Refusal{intake.TaskWorkRemoved("x", []string{"pull request #42"})}), before)
}
