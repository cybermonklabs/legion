package workflow

import (
	"context"
	"fmt"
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

func TestATaskThatHasNotRunGetsAnImplementerBeforeItsFirstReader(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	key := root.Key
	seedTasks(t, pool, key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
			doesNotMerge: true, state: record.TaskDone, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"},
			doesNotMerge: true, state: record.TaskDone, place: stepPlace(2)},
		planTask{id: "cutover", steps: []string{"tester", "reviewer", "acceptance:owner"}, agents: []claim.Agent{"tester", "reviewer-3", ""},
			needs: []string{"a", "b"}, merges: true, state: record.TaskWaiting})
	inputs := stepRowsOf(t, pool, key, root.Generation, "a", "b")

	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return engine.startReady(ctx, tx, issue, stored, "", "task b passed its last step")
	})

	want := []string{"cutover 1 implementer implementer-3", "cutover 2 tester tester", "cutover 3 reviewer reviewer-3", "cutover 4 acceptance "}
	if got := stepRowsOf(t, pool, key, root.Generation, "cutover"); !slices.Equal(got, want) {
		t.Fatalf("cutover's steps at its first start = %q, want %q: an implementer named for no agent of the issue before its tester", got, want)
	}
	if got := stepRowsOf(t, pool, key, root.Generation, "a", "b"); !slices.Equal(got, inputs) {
		t.Fatalf("the inputs' steps = %q, want them as they were, %q", got, inputs)
	}
	if starts := startsOfTask(t, pool, key, claim.RoleImplementer, "cutover"); len(starts) != 1 {
		t.Fatalf("cutover's implementer starts = %+v, want one: the first step that runs is the added implementer", starts)
	}
	if starts := startsOfTask(t, pool, key, claim.RoleTester, "cutover"); len(starts) != 0 {
		t.Fatalf("cutover's tester starts = %+v, want none before the implementer prepares the branch", starts)
	}
	assertTask(t, tasksOf(t, pool, engine, key), "cutover", record.TaskRunning, stepPlace(1))
	assertAddedImplementer(t, pool, key, "cutover", "implementer-3", 1)
}

func TestTheFirstStepAddsTheImplementerToTheOwnersPlanItCarries(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	pool := migratedPool(t)
	engine := returnEngine()
	unprepared := []planTask{
		{id: "in", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
			doesNotMerge: true, state: record.TaskWaiting},
		{id: "check", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-2"},
			needs: []string{"in"}, merges: true, state: record.TaskWaiting},
	}
	recordedAt(t, pool, child, "LEGION-208")
	seedOwnerPlan(t, pool, child, 1, 1, claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)), unprepared...)
	recordedAt(t, pool, child, child)
	seedOwnerPlan(t, pool, child, 0, 2, claim.Token(treeRoleToken(t, child, claim.RoleArchitect)), unprepared...)

	firstStep(t, pool, engine, child)

	if got := planStandingOf(t, pool, engine, child, 1).versions; !slices.Equal(got, []string{"2 owner"}) {
		t.Fatalf("the plan versions the run holds = %q, want the owner's version 2 the first step carries", got)
	}
	want := []string{"check 1 implementer implementer-2", "check 2 reviewer reviewer-2"}
	if got := stepRowsOf(t, pool, child, 1, "check"); !slices.Equal(got, want) {
		t.Fatalf("check's steps in the carried plan = %q, want %q", got, want)
	}
	if got := stepRowsOf(t, pool, child, 1, "in"); !slices.Equal(got, []string{"in 1 implementer implementer", "in 2 reviewer reviewer"}) {
		t.Fatalf("in's steps in the carried plan = %q, want them as given", got)
	}
	if stopped := noticesOf(t, pool, child, "task-stopped"); len(stopped) != 0 {
		t.Fatalf("the first step stopped a task of the carried plan: %+v", stopped)
	}
	assertAddedImplementer(t, pool, child, "check", "implementer-2", 1)
}

func TestAPlanGivenBeforeItsIssueIsRecordedTellsTheArchitectOnceTheIssueRuns(t *testing.T) {
	t.Parallel()
	const key = "LEGION-209"
	pool := migratedPool(t)
	engine := returnEngine()
	seedOwnerPlan(t, pool, key, 0, 1, claim.Token(treeRoleToken(t, key, claim.RoleArchitect)),
		planTask{id: "in", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
			doesNotMerge: true, state: record.TaskWaiting},
		planTask{id: "check", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-2"},
			needs: []string{"in"}, merges: true, state: record.TaskWaiting})
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	if rows := issueOutboxOf(t, pool, key, string(record.OutboxKindNotice)); len(rows) != 0 {
		t.Fatalf("the boot queued %d notices for %s, which no record holds yet; want none", len(rows), key)
	}
	if got := stepRowsOf(t, pool, key, 0, "check"); !slices.Equal(got, []string{"check 1 reviewer reviewer-2"}) {
		t.Fatalf("check's steps before the issue runs = %q, want them as given", got)
	}

	recordedAt(t, pool, key, key)
	firstStep(t, pool, engine, key)

	if got := stepRowsOf(t, pool, key, 1, "check"); !slices.Equal(got, []string{"check 1 implementer implementer-2", "check 2 reviewer reviewer-2"}) {
		t.Fatalf("check's steps once the issue runs = %q, want the implementer before its reviewer", got)
	}
	assertAddedImplementer(t, pool, key, "check", "implementer-2", 1)
	if recorded := issueOf(t, pool, engine, key); recorded.Tree != key {
		t.Fatalf("%s's record names the tree %q, want %s: its notice routes by it", key, recorded.Tree, key)
	}
}

// A task that began under the earlier release, waiting for a join no step of its plan prepares,
// keeps its saved start across the upgrade: the upgrade preserves a begun task and its attempt, so
// the task runs its own step with the brief it saved, and nothing tells the architect it stopped.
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
			Needs: task.needs, State: task.state, Place: task.place, Merges: task.merges, DoesNotMerge: task.doesNotMerge})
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

func assertAddedImplementer(t *testing.T, pool *pgxpool.Pool, key, task string, agent claim.Agent, at int) {
	t.Helper()
	var added []record.Notice
	for _, notice := range noticesOf(t, pool, key, "plan-not-taken") {
		if strings.HasPrefix(notice.Reason, "Legion added the implementer ") {
			added = append(added, notice)
		}
	}
	want := "Legion added the implementer " + string(agent) + " as step " + strconv.Itoa(at) + " of task " + task + " of " + key + " "
	if len(added) != 1 || added[0].Role != claim.RoleArchitect || !strings.HasPrefix(added[0].Reason, want) {
		t.Fatalf("the notices of an added implementer of %s = %+v, want one to the architect starting %q", key, added, want)
	}
}

func TestALaterVersionThatRestatesAnUnpreparedTaskIsTakenAndTheArchitectIsToldOnce(t *testing.T) {
	t.Parallel()
	version := func(t *testing.T, key string, generation uint64, text string, role string) intake.PlanGiven {
		input := keyed(t, "a", "", []string{"implementer", "reviewer"})
		input.DoesNotMerge = true
		delivery := keyed(t, "c", text, []string{role}, "a")
		delivery.Merges = true
		return laterVersion(t, key, generation, 2, input, delivery)
	}
	restated := func(t *testing.T, key string, generation uint64) intake.PlanGiven {
		return version(t, key, generation, " Restated.", "reviewer")
	}
	roles := func(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) string {
		t.Helper()
		var words []string
		for _, row := range stepRowsOf(t, pool, key, generation, "c") {
			words = append(words, strings.Join(strings.Fields(row)[1:3], " "))
		}
		return strings.Join(words, ", ")
	}
	added := func(t *testing.T, pool *pgxpool.Pool, key string) int {
		t.Helper()
		n := 0
		for _, notice := range noticesOf(t, pool, key, "plan-not-taken") {
			if strings.HasPrefix(notice.Reason, "Legion added the implementer ") {
				n++
			}
		}
		return n
	}
	seed := func(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
		t.Helper()
		pool, engine := migratedPool(t), returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"},
				doesNotMerge: true, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-2"},
				needs: []string{"a"}, merges: true, state: record.TaskWaiting})
		return pool, engine, root
	}
	t.Run("a restatement after the workflow added the implementer keeps it and tells nobody again", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := seed(t)
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			_, err = engine.addImplementer(ctx, tx, issue, stored, "c")
			return err
		})
		mustTake(t, "version 2, which restates c without the implementer", applyFactsRaw(t, pool, engine)("version-2", restated(t, root.Key, root.Generation)))
		if got := roles(t, pool, root.Key, root.Generation); got != "1 implementer, 2 reviewer" {
			t.Fatalf("c's steps after version 2 = %q, want the implementer the workflow added kept before its reviewer", got)
		}
		if n := added(t, pool, root.Key); n != 1 {
			t.Fatalf("the notices of an added implementer = %d, want the one the workflow sent when it added it", n)
		}
	})
	t.Run("a restatement of a waiting task the workflow has not prepared is taken and the first start tells the architect once", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := seed(t)
		mustTake(t, "version 2, which restates c without the implementer", applyFactsRaw(t, pool, engine)("version-2", restated(t, root.Key, root.Generation)))
		if got, n := roles(t, pool, root.Key, root.Generation), added(t, pool, root.Key); got != "1 reviewer" || n != 0 {
			t.Fatalf("c's steps after version 2 = %q with %d notices of an added implementer, want the architect's own steps and no notice before c starts", got, n)
		}
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), stepPlace(2), record.TaskDone)
		})
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			return engine.startReady(ctx, tx, issue, stored, "", "task a passed its last step")
		})
		if got := roles(t, pool, root.Key, root.Generation); got != "1 implementer, 2 reviewer" {
			t.Fatalf("c's steps at its first start = %q, want the implementer before its reviewer", got)
		}
		if n := added(t, pool, root.Key); n != 1 {
			t.Fatalf("the notices of an added implementer after c's first start = %d, want one", n)
		}
	})
	t.Run("a version that changes the steps of a task the workflow prepared is refused as on main", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := seed(t)
		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			_, err = engine.addImplementer(ctx, tx, issue, stored, "c")
			return err
		})
		changed := version(t, root.Key, root.Generation, "", "tester")
		result := applyFactsRaw(t, pool, engine)("version-2", changed)
		if result.Refusal == nil || !strings.Contains(fmt.Sprintf("%+v", *result.Refusal), "needs an implementer") {
			t.Fatalf("version 2, which gives c a tester and no implementer = %+v (refusal %+v), want the refusal that names the missing implementer", result, result.Refusal)
		}
		if got := roles(t, pool, root.Key, root.Generation); got != "1 implementer, 2 reviewer" {
			t.Fatalf("c's steps after the refused version = %q, want them unchanged", got)
		}
	})
	t.Run("control: a restatement of a task that ran is refused as on main", func(t *testing.T) {
		t.Parallel()
		pool, engine, root := seed(t)
		ranBefore(t, pool, root.Key, root.Generation, "c", "reviewer-2")
		result := applyFactsRaw(t, pool, engine)("version-2", restated(t, root.Key, root.Generation))
		if result.Refusal == nil || !strings.Contains(fmt.Sprintf("%+v", *result.Refusal), "needs an implementer") {
			t.Fatalf("version 2, which restates c that ran without an implementer = %+v (refusal %+v), want the refusal that names the missing implementer", result, result.Refusal)
		}
		if got := roles(t, pool, root.Key, root.Generation); got != "1 reviewer" {
			t.Fatalf("c's steps after the refused version = %q, want them unchanged", got)
		}
	})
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
