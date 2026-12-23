package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// joinRowsOf is each task_branch row of the outbox of key, oldest first, as `<task> at <generation>`.
func joinRowsOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select (payload->>'task') || ' at ' || (payload->>'generation') from outbox
		where kind = 'task_branch' and issue = $1 order by id`, key)
	if err != nil {
		t.Fatalf("read the task_branch rows of %s: %v", key, err)
	}
	named, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the task_branch rows of %s: %v", key, err)
	}
	return named
}

// joinEnds applies the end of task's join on its stored branch, needs, attempt and source heads,
// with no conflict, as the executor of its task_branch row applies it. In attestation mode its
// head is the fixture's task pull request head, or head-<task> before that pull request exists.
// The fact is applied raw (applyFactsRaw), so the end of one join does not end another.
func joinEnds(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var joined intake.TaskJoined
	var id string
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, _ := s.plan.TaskOf(task)
		id = fmt.Sprintf("task-joined:%s:%d:%s:%d:%v", key, issue.Generation, task, row.JoinAttempt, row.StepWaitSince)
		joined = intake.TaskJoined{Issue: key, Generation: issue.Generation, Task: task, Branch: row.BranchOf(key),
			Needs: row.Needs, Attempt: row.JoinAttempt}
		if s.plan.TaskAttestations {
			inputs, ready := s.plan.JoinInputs(task)
			if !ready {
				t.Fatalf("task %s has no passed input heads for its join", task)
			}
			joined.Head, joined.SourceHeads, joined.Inputs = "head-"+task, inputs, maps.Clone(inputs)
			pr, err := engine.scopePullRequestRow(ctx, tx, s)
			if err != nil {
				return err
			}
			if pr != nil {
				joined.Head = pr.HeadSHA
			}
		}
		return nil
	})
	joinFactSpent(t, "the end of the join of task "+task, applyFactsRaw(t, pool, engine)(id, joined))
}

// joinsEnd applies the end of the join of each task of key whose step waits for its join (joinEnds),
// in task id order, skipping any task whose start is held by its issue's wait on open Dispatch
// children (record.StartHeldByChildren), as the outbox applies the end of each join it ran: what a
// test whose act starts tasks on branches of their own reads once those joins ended.
func joinsEnd(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var stored *record.StoredPlan
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = engine.store.Plan(ctx, tx, key, issue.Generation)
		return err
	})
	if stored == nil {
		return
	}
	var waiting []string
	for _, row := range stored.Tasks {
		if row.State != record.TaskRunning || row.StepWait != record.StepWaitJoin || stored.Implements(row.Task) {
			continue
		}
		s, ok := scopeOn(issue, stored, row.Task)
		if ok && record.StartHeldByChildren(issue, stored, row.Task, s.walk.placePhase()) {
			continue
		}
		waiting = append(waiting, row.Task)
	}
	slices.Sort(waiting)
	for _, id := range waiting {
		joinEnds(t, pool, engine, key, id)
	}
}

// joinsEndAll is joinsEnd for each issue of the store that holds a running task whose step waits
// for its join, in key order: what a test that applies a fact of any issue reads once the joins the
// fact queued ended (applyFacts).
func joinsEndAll(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select distinct t.issue from plan_tasks t join issues i on i.key = t.issue and i.generation = t.generation
		where t.state = 'running' and t.step_wait = 'join' order by t.issue`)
	if err != nil {
		t.Fatalf("read the issues whose steps wait for their join: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the issues whose steps wait for their join: %v", err)
	}
	for _, key := range keys {
		joinsEnd(t, pool, engine, key)
	}
}

// roleBlock is the plan_task block of task id as a version gives it: "Do <id>." with text added,
// one step of role whose agent key is id, and needs.
func roleBlock(id, role, text string, needs ...string) plan.Task {
	return plan.Task{ID: id, Text: "Do " + id + "." + text, Needs: needs, Steps: []plan.Step{{Role: role, Key: id}}}
}

func TestAReadyTaskStartsWithoutAnOutboxWriteForItsGitHubWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
	onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return engine.startReady(ctx, tx, issue, stored, "", "")
	})
	for _, kind := range []string{"issue_branch", "task_branch", "task_pull_requests_close", "task_copy_remove"} {
		if rows := issueOutboxOf(t, pool, root.Key, kind); len(rows) != 0 {
			t.Errorf("ready task queued %d %s writes; want none", len(rows), kind)
		}
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("ready task queued %d implementer starts; want one", len(starts))
	}
}

func TestATesterStartsWithTwoInputRevisionsAndStaysStarted(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "x", steps: []string{"tester"}, agents: []claim.Agent{"tester-x"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return record.NewStore().SetJoinedHeads(t.Context(), tx, f.issue.Key, f.issue.Generation, "x", "", nil)
	})
	onStored(t, f.pool, f.engine, f.issue.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := f.engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return f.engine.startReady(ctx, tx, issue, stored, "", "")
	})
	assertWaits(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "x", stepPlace(1), record.StepWaitJoin)
	if starts := startsOfTask(t, f.pool, f.issue.Key, claim.RoleTester, "x"); len(starts) != 0 {
		t.Fatalf("tester started before its pull request was prepared: %+v", starts)
	}
	joinEnds(t, f.pool, f.engine, f.issue.Key, "x")
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)["x"]
	for range 2 {
		settleOnce(t, f.pool, f.engine, f.issue.Key)
	}
	after := tasksOf(t, f.pool, f.engine, f.issue.Key)["x"]
	want := map[string]string{"a": "head-a", "b": "head-b"}
	if !maps.Equal(after.JoinedInputs, want) || after.JoinedHead != "head-x" {
		t.Errorf("tester recorded inputs %v at head %q; want %v at head-x", after.JoinedInputs, after.JoinedHead, want)
	}
	if after.Counts.Pass != before.Counts.Pass || after.JoinAttempt != before.JoinAttempt {
		t.Errorf("two settles changed the tester's pass/attempt from %d/%d to %d/%d",
			before.Counts.Pass, before.JoinAttempt, after.Counts.Pass, after.JoinAttempt)
	}
	if starts := roleStartsOf(t, f.pool, f.issue.Key, claim.RoleTester); len(starts) != 1 ||
		!strings.Contains(starts[0].Task, "a at `head-a`") || !strings.Contains(starts[0].Task, "b at `head-b`") {
		t.Errorf("tester starts = %+v, want one start naming both input revisions", starts)
	}
}

func TestEachImplementationTaskStartBypassesBranchPreparation(t *testing.T) {
	t.Parallel()
	t.Run("the first start of a task records both input revisions", func(t *testing.T) {
		t.Parallel()
		f := newAttestationFixture(t,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"impl-c"}, state: record.TaskPassed, place: stepPlace(1)},
			planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting})
		pool, engine, root := f.pool, f.engine, f.issue
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.SetJoinedHeads(t.Context(), tx, root.Key, root.Generation, "d", "stale-join", nil)
		})

		onStored(t, pool, engine, root.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			stored, err := engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
			if err != nil {
				return err
			}
			return engine.startReady(ctx, tx, issue, stored, "", "")
		})

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("implementation start queued branch preparation: %v", rows)
		}
		d := tasksOf(t, pool, engine, root.Key)["d"]
		want := map[string]string{"a": "head-a", "c": "head-c"}
		if d.JoinedHead != "" || !maps.Equal(d.JoinedInputs, want) {
			t.Errorf("d recorded %v at %q, want %v and no joined head", d.JoinedInputs, d.JoinedHead, want)
		}

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 ||
			!strings.Contains(starts[0].Task, "a at `head-a`") || !strings.Contains(starts[0].Task, "c at `head-c`") {
			t.Fatalf("implementer starts = %+v, want one start naming both input revisions", starts)
		}
	})
	t.Run("a restart preserves the move back", func(t *testing.T) {
		t.Parallel()
		// z, needing a, c and x and never started, is each version's one task that no task needs,
		// as intake requires (record.HoldPlanSinks).
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"reviewer:a"}, agents: []claim.Agent{"rev-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:c", "tester:c"}, agents: []claim.Agent{"impl-c", "impl-c"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "x", steps: []string{"tester:x"}, agents: []claim.Agent{"test-x"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "z", steps: []string{"reviewer:z"}, agents: []claim.Agent{"rev-z"}, needs: []string{"a", "c", "x"}, state: record.TaskWaiting})
		seedTaskBranch(t, pool, root.Key, "a", "legion/"+root.Key)
		seedTaskBranch(t, pool, root.Key, "c", "legion/"+root.Key+".c")
		stopTasks(t, pool, root.Key, root.Generation, "c")

		// c's own tester attests it, so the version's change of c's text is no change of a task no
		// step attests (plan.UnattestedSince).
		mustTake(t, "version 2", applyFactsRaw(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			roleBlock("a", "reviewer", ""), keyed(t, "c", " Again.", []string{"implementer:c", "tester:c"}, "x"), roleBlock("x", "tester", ""),
			roleBlock("z", "reviewer", "", "a", "c", "x"))))

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Fatalf("the task_branch rows of %s after version 2 = %v, want none", root.Key, rows)
		}

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(1), record.StepWaitNone)
		run := entryOf(t, pool, root.Key, claim.RoleImplementer)
		if run.Ref.Place() != stepPlace(1).StepPlace("c") || run.Entry.Entry == 0 || !run.Entry.MovedBack {
			t.Fatalf("the implementer's run after c's restart is %+v, want c's first step with an entry raised as a move back", run)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Fatalf("the implementer's starts of %s after c's restart = %+v, want c's one", root.Key, starts)
		}
	})
	t.Run("a move back to a first step joins nothing", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "d", steps: []string{"implementer:d", "reviewer:d"}, agents: []claim.Agent{"impl-d", "rev-d"}, needs: []string{"x"},
				state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "x", steps: []string{"tester:x"}, agents: []claim.Agent{"test-x"}, state: record.TaskDone, place: stepPlace(1)})
		seedTaskBranch(t, pool, root.Key, "d", "legion/"+root.Key+".d")

		taskMovesRaw(t, pool, engine, root.Key, "d", TriggerReviewRejected, "The review requests changes.")

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Errorf("the task_branch rows of %s after d moved back = %v, want none: a move back is no start of the task", root.Key, rows)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Errorf("the implementer's starts of %s after d moved back = %+v, want d's one", root.Key, starts)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "d", stepPlace(1), record.StepWaitNone)
	})
	t.Run("the task that holds the issue's branch and needs none starts at once", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
			planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting})

		firstStepRaw(t, pool, engine, root.Key)

		if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
			t.Errorf("the task_branch rows of %s = %v, want none: a holds the issue's own branch and needs nothing", root.Key, rows)
		}
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
			t.Errorf("the implementer's starts of %s = %+v, want a's one", root.Key, starts)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1), record.StepWaitNone)
	})
}

func TestAJoinThatWaitedAtAReadmissionStartsAgain(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		next := f.issue
		next.Generation++
		if err := recordtest.WriteIssue(t.Context(), tx, f.engine.store, next); err != nil {
			return err
		}
		if err := f.engine.store.CarryPlan(t.Context(), tx, f.issue.Key, f.issue.Generation, next.Generation, true); err != nil {
			return err
		}
		return f.engine.store.MarkRunStarted(t.Context(), tx, next.Key, next.Generation, next.Key, stepClock, true)
	})

	settleOnce(t, f.pool, f.engine, f.issue.Key)
	assertRecoveredImplementationStart(t, f, attempt)
	settleOnce(t, f.pool, f.engine, f.issue.Key)
	assertRecoveredImplementationStart(t, f, attempt)
}

func TestALegacyPreparationResultCannotStartAnImplementationTask(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	legacy := intake.TaskJoined{Issue: f.issue.Key, Generation: f.issue.Generation, Task: "d",
		Branch: f.pulls["d"].Branch, Needs: []string{"a"}, Attempt: attempt,
		Head: "obsolete-merge", Inputs: map[string]string{"a": "head-a"}, SourceHeads: map[string]string{"a": "head-a"}}
	joinFactSpent(t, "the obsolete preparation result", applyFactsRaw(t, f.pool, f.engine)("legacy-preparation", legacy))

	settleOnce(t, f.pool, f.engine, f.issue.Key)
	assertRecoveredImplementationStart(t, f, attempt)
}

func TestALegacyImplementationJoinWaitsAgainForRegressedInputs(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.MoveTask(t.Context(), tx, storedTaskID(t, tx, f.engine.store, f.issue.Key, f.issue.Generation, "a"),
			stepPlace(1), record.TaskRunning)
	})
	settleOnce(t, f.pool, f.engine, f.issue.Key)
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
	if d := tasks["d"]; d.StepWait != record.StepWaitNone || d.JoinAttempt != attempt || d.StartTask != legacyImplementationBrief {
		t.Fatalf("parked task = %+v, want the saved start at attempt %d, with no step wait", d, attempt)
	}
	assertNothingStarted(t, f.pool, f.issue.Key, "d", stepPlace(1))

	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.MoveTask(t.Context(), tx, tasks["a"].ID, stepPlace(1), record.TaskDone)
	})
	onStored(t, f.pool, f.engine, f.issue.Key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		stored, err := f.engine.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		return f.engine.startReady(ctx, tx, issue, stored, "", "")
	})
	assertRecoveredImplementationStart(t, f, attempt)
}

func TestALegacyImplementationJoinWaitsForItsOpenChild(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	mirrorChild(t, f.pool, cwChild, f.issue.Key, "todo", 1)
	cwOwnedWait(t, f.pool, f.issue.Key, "d", phase.Implementing, phase.AwaitingChildren, "in_progress")
	settleOnce(t, f.pool, f.engine, f.issue.Key)
	assertWaits(t, tasksOf(t, f.pool, f.engine, f.issue.Key), "d", stepPlace(1), record.StepWaitJoin)
	assertNothingStarted(t, f.pool, f.issue.Key, "d", stepPlace(1))

	returnsFromChildren(t, f.pool, f.engine, f.issue.Key)
	assertRecoveredImplementationStart(t, f, attempt)
}

const legacyImplementationBrief = "Continue with the saved implementation brief."

func legacyImplementerStart(t *testing.T) (*attestationFixture, int) {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "d", steps: []string{"implementer"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a"}, state: record.TaskWaiting})
	issueOf(t, f.pool, f.engine, f.issue.Key)
	var attempt int
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, key, gen, store := t.Context(), f.issue.Key, f.issue.Generation, f.engine.store
		if err := store.MoveTask(ctx, tx, storedTaskID(t, tx, store, key, gen, "d"), stepPlace(1), record.TaskRunning); err != nil {
			return err
		}
		var err error
		attempt, err = store.WaitForJoin(ctx, tx, key, gen, "d", stepClock)
		if err != nil {
			return err
		}
		return store.KeepWaitedStart(ctx, tx, key, gen, "d",
			record.WaitedStart{StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: legacyImplementationBrief})
	})
	standAsRows(t, f.pool, f.issue.Key)
	return f, attempt
}

func assertRecoveredImplementationStart(t *testing.T, f *attestationFixture, attempt int) {
	t.Helper()
	key := f.issue.Key
	d := tasksOf(t, f.pool, f.engine, key)["d"]
	if want := map[string]string{"a": "head-a"}; d.State != record.TaskRunning || d.StepWait != record.StepWaitNone ||
		d.JoinAttempt != attempt || d.JoinedHead != "" || !maps.Equal(d.JoinedInputs, want) {
		t.Errorf("recovered task = %+v, want running at attempt %d with %v and no joined head", d, attempt, want)
	}
	starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "d")
	if len(starts) != 1 || !strings.Contains(starts[0].Task, legacyImplementationBrief) {
		t.Fatalf("recovered starts = %+v, want one with the saved brief", starts)
	}
	if rows := joinRowsOf(t, f.pool, key); len(rows) != 0 {
		t.Errorf("recovering the implementation start queued branch preparation: %v", rows)
	}
}

func TestACarriedImplementerGetsTheCommandToPrepareItsBranch(t *testing.T) {
	t.Parallel()
	f, attempt := legacyImplementerStart(t)
	key := f.issue.Key
	branch := f.pulls["d"].Branch
	oldOffer := preparedCopyOffer(branch, key+".d")
	old := workingCopyLineOf(key+".d", "/old-copy") + "\n" + oldOffer + legacyImplementationBrief
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		return f.engine.store.KeepWaitedStart(t.Context(), tx, key, f.issue.Generation, "d", record.WaitedStart{
			StepWaitFrom: phase.Reviewing, StartMovedBack: true, StartTask: old,
		})
	})

	settleOnce(t, f.pool, f.engine, key)
	assertRecoveredImplementationStart(t, f, attempt)
	starts := startsOfTask(t, f.pool, key, claim.RoleImplementer, "d")
	if len(starts) != 1 {
		t.Fatalf("expected one carried implementation start, got %d", len(starts))
	}
	want := "legion working-copy --branch " + branch + " --from head-a"
	if text := starts[0].Task; !strings.Contains(text, want) || !strings.Contains(text, "a at `head-a`") || strings.Contains(text, oldOffer) {
		t.Fatalf("carried start did not replace its old preparation command with %q: %q", want, text)
	}
}

// A plan with one implementation task still assigns it the issue's branch.
func TestThePlansOneTaskStartsAtOnceOnTheIssuesBranch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting})

	firstStepRaw(t, pool, engine, root.Key)

	if rows := joinRowsOf(t, pool, root.Key); len(rows) != 0 {
		t.Errorf("the task_branch rows of %s = %v, want none: a holds the issue's own branch and needs nothing", root.Key, rows)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Errorf("the implementer's starts of %s = %+v, want a's one", root.Key, starts)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	if branch := tasks["a"].BranchOf(root.Key); branch != claim.IssueBranch(root.Key) {
		t.Errorf("task a works on %s, want the issue's own branch %s", branch, claim.IssueBranch(root.Key))
	}
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitNone)
}
