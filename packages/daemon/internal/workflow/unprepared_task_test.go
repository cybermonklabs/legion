package workflow

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestABegunTaskWaitingForAJoinNoStepPreparesKeepsItsStartAcrossTheUpgrade(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ran  bool
	}{
		{name: "the step has not run"},
		{name: "an earlier run of the step stands", ran: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAttestationFixture(t,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-d"}, needs: []string{"a"}, state: record.TaskWaiting})
			key, gen := f.issue.Key, f.issue.Generation
			issueOf(t, f.pool, f.engine, key)
			if tc.ran {
				seedRunAt(t, f.pool, key, gen, record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 1}, agentClaim(t, key, "rev-d"),
					record.RunEntry{Entry: 1, Task: "the earlier review"}, stepClock, false)
			}
			seedRecord(t, f.pool, func(tx pgx.Tx) error {
				ctx, store := t.Context(), f.engine.store
				if err := store.MoveTask(ctx, tx, storedTaskID(t, tx, store, key, gen, "d"), stepPlace(1), record.TaskRunning); err != nil {
					return err
				}
				if _, err := recordtest.SeedLegacyJoinWait(ctx, tx, key, gen, "d", stepClock); err != nil {
					return err
				}
				return store.KeepWaitedStart(ctx, tx, key, gen, "d",
					record.WaitedStart{StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: "Continue with the saved review brief."})
			})
			standAsRows(t, f.pool, key)
			steps, runs := stepRowsOf(t, f.pool, key, gen, "d"), runRowsOf(t, f.pool, key, gen, "d")

			for boot := range 2 {
				if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(f.pool), "daemon", "boot:LEGION:"+strconv.Itoa(boot+1),
					intake.DaemonBooted{Boot: int64(boot + 1)}, f.engine, admissionStub{}); err != nil {
					t.Fatalf("apply boot %d: %v", boot+1, err)
				}
				settleOnce(t, f.pool, f.engine, key)
				assertTask(t, tasksOf(t, f.pool, f.engine, key), "d", record.TaskRunning, stepPlace(1))
				if starts := startsOfTask(t, f.pool, key, claim.RoleReviewer, "d"); len(starts) != 1 {
					t.Fatalf("after boot %d d's reviewer starts = %+v, want the one its saved start resumes: the upgrade preserves a begun task", boot+1, starts)
				}
				if got := stepRowsOf(t, f.pool, key, gen, "d"); !slices.Equal(got, steps) {
					t.Fatalf("after boot %d d's steps = %q, want them as they were, %q: a task that began is not renumbered", boot+1, got, steps)
				}
				if stopped := noticesOf(t, f.pool, key, "task-stopped"); len(stopped) != 0 {
					t.Fatalf("after boot %d the task-stopped notices = %+v, want none: a begun task finishes under its original attempt", boot+1, stopped)
				}
				if added := noticesOf(t, f.pool, key, "plan-not-taken"); len(added) != 0 {
					t.Fatalf("after boot %d the plan-not-taken notices = %+v, want none", boot+1, added)
				}
			}
			// Every run that stood before the boots stands unchanged, and the resumed start adds the one
			// run it opens: a preserved task keeps its own history and takes the next run of its step.
			got := runRowsOf(t, f.pool, key, gen, "d")
			if len(got) != len(runs)+1 || !slices.Equal(got[:len(runs)], runs) {
				t.Fatalf("d's runs after the boots = %q, want the earlier ones unchanged (%q) and one more, the resumed start's", got, runs)
			}
			if !strings.Contains(got[len(got)-1], ",open,") {
				t.Fatalf("d's newest run = %q, want it open: the saved start resumed", got[len(got)-1])
			}
		})
	}
}

func TestATaskThatRanIsNotRenumberedWhenItStartsAgain(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"reviewer"}, agents: []claim.Agent{"rev-d"}, needs: []string{"a"}, state: record.TaskWaiting})
	key, gen := f.issue.Key, f.issue.Generation
	issueOf(t, f.pool, f.engine, key)
	seedRunAt(t, f.pool, key, gen, record.StepPlace{Task: "d", Kind: record.PlaceStep, Place: 1}, agentClaim(t, key, "rev-d"),
		record.RunEntry{Entry: 1, Task: "the earlier review"}, stepClock, false)
	steps := stepRowsOf(t, f.pool, key, gen, "d")

	onStored(t, f.pool, f.engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := f.engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return f.engine.startReady(ctx, tx, issue, stored, "", "task a passed its last step")
	})

	if got := stepRowsOf(t, f.pool, key, gen, "d"); !slices.Equal(got, steps) {
		t.Fatalf("d's steps after its restart = %q, want them as they were, %q", got, steps)
	}
	if added := noticesOf(t, f.pool, key, "plan-not-taken"); len(added) != 0 {
		t.Fatalf("the restart of d queued %+v, want no notice of an added step", added)
	}
	if starts := startsOfTask(t, f.pool, key, claim.RoleReviewer, "d"); len(starts) != 1 {
		t.Fatalf("d's reviewer starts after its restart = %+v, want one at its first step", starts)
	}
}

func seedOwnerPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, version int, giver claim.Token, tasks ...planTask) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: version, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: giver, GivenAt: stepClock}
	roles := plan.BuiltinRoles()
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		rows = append(rows, record.PlanTask{Issue: key, Generation: generation, Task: task.id, PlanVersion: version, BlockText: "Do " + task.id + ".",
			Needs: task.needs, State: task.state, Place: task.place})
		for i, word := range task.steps {
			role, agentKey, joined := stepWord(word)
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task.id, Position: i + 1, Role: role, AgentKey: agentKey,
				Type: seedTypeOf(roles, role), Agent: task.agents[i], Together: joined})
		}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, generation, version, planRolesOf(key, generation, version, steps, nil))
	})
}

func ranBefore(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string, agent claim.Agent) {
	t.Helper()
	seedRunAt(t, pool, key, generation, record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 1}, agentClaim(t, key, agent),
		record.RunEntry{Entry: 1, Task: "an earlier run of task " + task}, stepClock.Add(-time.Hour), false)
}

func stepRowsOf(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, tasks ...string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select task || ' ' || position || ' ' || role || ' ' || agent from plan_steps
		where issue = $1 and generation = $2 and task = any($3) order by task, position`, key, int64(generation), tasks)
	if err != nil {
		t.Fatalf("read the steps of %v of %s: %v", tasks, key, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the steps of %v of %s: %v", tasks, key, err)
	}
	return got
}

func runRowsOf(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, task string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select row(kind, place, starts, claim, run, record)::text from step_starts
		where issue = $1 and generation = $2 and task = $3 order by kind, place, starts`, key, int64(generation), task)
	if err != nil {
		t.Fatalf("read the runs of %s of %s: %v", task, key, err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the runs of %s of %s: %v", task, key, err)
	}
	return got
}

func TestAReaderOfOneInputThatNeedsNoBranchOfItsOwnKeepsItsStepsWhenRestatedAndStarted(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "look", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a"}, state: record.TaskWaiting},
		planTask{id: "m", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a", "look"}, state: record.TaskWaiting})
	lookSteps := func() []string {
		t.Helper()
		var roles []string
		for _, row := range stepRowsOf(t, pool, root.Key, root.Generation, "look") {
			roles = append(roles, strings.Fields(row)[2])
		}
		return roles
	}
	mustTake(t, "version 2, which restates look", applyFactsRaw(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer"}), keyed(t, "look", " Inspect a.", []string{"reviewer"}, "a"),
		keyed(t, "m", "", []string{"implementer"}, "a", "look"))))
	if got := lookSteps(); !slices.Equal(got, []string{"reviewer"}) {
		t.Fatalf("look's steps after version 2 = %q, want its one reviewer: it merges nothing, joins one input and implements nothing", got)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), stepPlace(1), record.TaskDone)
	})
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return engine.startReady(ctx, tx, issue, stored, "", "task a passed its last step")
	})
	if got := lookSteps(); !slices.Equal(got, []string{"reviewer"}) {
		t.Fatalf("look's steps at its first start = %q, want its one reviewer", got)
	}
	if starts := startsOfTask(t, pool, root.Key, claim.RoleReviewer, "look"); len(starts) != 1 {
		t.Fatalf("look's reviewer starts = %+v, want one: its reviewer reads a's head and needs no branch of its own", starts)
	}
	if starts := startsOfTask(t, pool, root.Key, claim.RoleImplementer, "look"); len(starts) != 0 {
		t.Fatalf("look's implementer starts = %+v, want none", starts)
	}
	for _, notice := range noticesOf(t, pool, root.Key, "plan-not-taken") {
		if strings.HasPrefix(notice.Reason, "Legion added the implementer ") {
			t.Fatalf("a notice of an added implementer was queued: %+v", notice)
		}
	}
}
