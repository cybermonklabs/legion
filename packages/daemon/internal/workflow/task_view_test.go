package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// planTask is one task of a plan these tests write through the store: its id, each of its steps
// as `role` or `role:key` with the name of the step's agent beside it, the tasks it needs, and
// where it stands. The agents are named as given, not by record.NameAgents: the store writes the
// names a test gives, so a plan of several tasks of one role names each agent as the test needs.
type planTask struct {
	id     string
	steps  []string
	agents []claim.Agent
	needs  []string
	state  record.TaskState
	place  record.TaskPlace
}

// seedTasks writes version 1 of the owner's plan of key at generation, holding tasks: each task's
// block is "Do <id>.", and each step takes the type its role has among Legion's own roles. A task
// whose own steps passed keeps their head, "head-<id>". The store writes each task at the case's
// place, then updates the issue's copy from those rows (standAsRows). The issue must be recorded.
func seedTasks(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, tasks ...planTask) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	roles := plan.BuiltinRoles()
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		rows = append(rows, record.PlanTask{Issue: key, Generation: generation, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
			Needs: task.needs, State: task.state, Place: task.place})
		for i, word := range task.steps {
			role, agentKey, _ := strings.Cut(word, ":")
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task.id, Position: i + 1, Role: role, AgentKey: agentKey,
				Type: roles[role].Type, Agent: task.agents[i]})
		}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		if err := records.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		for _, task := range tasks {
			if !task.state.StepsPassed() {
				continue
			}
			head := "head-" + task.id
			if err := records.SetPassedHead(ctx, tx, key, generation, task.id, head); err != nil {
				return err
			}
			if err := records.SetJoinedHeads(ctx, tx, key, generation, task.id, head, nil); err != nil {
				return err
			}
		}
		return nil
	})
	standAsRows(t, pool, key)
}

// addTasksBesideChildWait applies the owner's next plan fact, as register_plan does, without
// changing the existing owner's held start.
func addTasksBesideChildWait(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, added ...plan.Task) {
	t.Helper()
	before := issueOf(t, pool, engine, key)
	if before.Phase != phase.AwaitingChildren || before.ChildrenWait == nil || before.ChildrenWait.Owner == (record.TaskID{}) {
		t.Fatalf("before adding unrelated tasks, %s stands in %s under %+v, want awaiting_children with its owner", key, before.Phase, before.ChildrenWait)
	}
	stored := planStandingOf(t, pool, engine, key, before.Generation).plan
	next := heldPlan(stored, intake.HeldPlan{})
	next.Version++
	next.Tasks = append(next.Tasks, added...)
	applyRefusingNothing(t, pool, engine, laterVersion(t, key, before.Generation, next.Version, next.Tasks...))
	joinsEnd(t, pool, engine, key)
	after := issueOf(t, pool, engine, key)
	if after.Phase != phase.Implementing || !reflect.DeepEqual(after.ChildrenWait, before.ChildrenWait) {
		t.Fatalf("after adding unrelated tasks, %s stands in %s under %+v, want their implementing phase and the unchanged wait %+v",
			key, after.Phase, after.ChildrenWait, before.ChildrenWait)
	}
}

// onTask runs act in one transaction, as a fact applies it (applyInTx), on the scope of task of key
// (Engine.scopeOf).
func onTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, act func(ctx context.Context, tx pgx.Tx, s TaskScope) error) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		s, err := engine.scopeOf(ctx, tx, *issue, task)
		if err != nil {
			return err
		}
		return act(ctx, tx, s)
	})
}

// taskMovesRaw runs one task's transition without settling its GitHub join. It reads the task's
// own report row and pull request, not those of another task that determines the issue's phase.
func taskMovesRaw(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, trigger TriggerKind, reason string) {
	t.Helper()
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.scopePullRequest(ctx, tx, s)
		if err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, s.walk.endingRole(s.at()))
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, trigger, record.TaskPlace{}, row, pr, reason)
	})
}

// taskMoves is taskMovesRaw, then the end of the join of each task whose step waits for one. A
// move to done starts each task whose needs it made done, and a task that starts on a branch of
// its own waits for the join of its needs, so the join of each such task ends after the move
// (joinsEnd), as the outbox's row of it would end it: the test reads the plan as the start left it.
func taskMoves(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, trigger TriggerKind, reason string) {
	t.Helper()
	taskMovesRaw(t, pool, engine, key, task, trigger, reason)
	joinsEnd(t, pool, engine, key)
}

// tasksOf is each task of the plan of key at its generation as the store holds it now, by id.
func tasksOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) map[string]record.PlanTask {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var stored *record.StoredPlan
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = engine.store.Plan(ctx, tx, key, issue.Generation)
		return err
	})
	if stored == nil {
		t.Fatalf("%s has no plan at generation %d", key, issue.Generation)
	}
	return tasksIn(stored)
}

// assertTask fails unless task of tasks stands in state at place.
func assertTask(t *testing.T, tasks map[string]record.PlanTask, task string, state record.TaskState, place record.TaskPlace) {
	t.Helper()
	got, ok := tasks[task]
	if !ok || got.State != state || got.Place != place {
		t.Fatalf("task %s is %s at %+v (held by the plan: %t), want %s at %+v", task, got.State, got.Place, ok, state, place)
	}
}

// A task that does not merge is done when its last step passes: with task a, `implementer
// reviewer`, at its review and task b, `implementer`, needing it, so b is the plan's one task that
// merges, a's approved review leaves a done at step 2 and starts no retro of a's, since a does not
// merge. The issue does not leave the workflow: b, whose need is done, starts at its first step in
// the same transaction (startReady), the issue stands in implementing, and Legion writes no status
// of done and begins no linger.
//
// The fault it catches is a task that does not merge running a retro and a merge of its own, or an
// issue that leaves the workflow when one of its tasks is done (its control: the transition's leave
// on its row's done rather than on the phase its tasks put the issue in).
func TestATaskThatPassesItsLastStepIsDoneAndTheIssueGoesOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskWaiting})

	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	if starts, rows := retroStarts(t, pool, root.Key); starts != 0 || rows != 0 {
		t.Fatalf("the retro of %s counts %d starts on %d rows, want none: task a does not merge", root.Key, starts, rows)
	}
	if retro := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(retro) != 0 {
		t.Fatalf("the starts of the implementer in retro = %+v, want none: task a does not merge", retro)
	}
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	issue := issueOf(t, pool, engine, root.Key)
	if issue.Phase != phase.Implementing || issue.Hold != nil || issue.Status == "done" || issue.Lingers() {
		t.Fatalf("%s after task a is done stands in %s (hold %+v), status %q, lingering %t; want implementing, where task b starts, with no done and no linger",
			root.Key, issue.Phase, issue.Hold, issue.Status, issue.Lingers())
	}
	for _, write := range statusWrites(t, pool, root.Key) {
		if write.Status == "done" {
			t.Fatalf("the status writes of %s hold %+v, want no done: the issue goes on", root.Key, write)
		}
	}
}

// A move of one task writes the issue in the phase its tasks put it in, with that phase's Dispatch
// status: with task a at its implementer's step, with its own pull request, and task b at its
// review, which holds the issue's branch and #42, b's review that requests changes takes b back to
// its implementer and writes the issue in implementing with the status in_progress, over the
// needs_review it showed; and a's implementation that passes takes a to its review and leaves the
// issue in implementing, where b now stands, writing no needs_review.
//
// The fault it catches is the issue that takes one task's phase as its own (its control: putScope
// writing the issue at the moving task's own standing, TaskScope.standing, in place of where its
// tasks put it, tasksStanding, under which the issue reads reviewing, a's phase, after a's move).
func TestAWriteOfAViewWritesTheIssuesDerivedPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	root.Status = "needs_review"
	seedIssue(t, pool, root)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "a")

	taskMoves(t, pool, engine, root.Key, "b", TriggerReviewRejected, changesBody)

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil || issue.Status != "in_progress" {
		t.Fatalf("%s after b's review requested changes stands in %s (hold %+v) with status %q, want implementing with in_progress", root.Key, issue.Phase, issue.Hold, issue.Status)
	}
	if writes := statusWrites(t, pool, root.Key); len(writes) != 1 || writes[0].Status != "in_progress" {
		t.Fatalf("the status writes of %s = %+v, want the one of in_progress", root.Key, writes)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil || issue.Status != "in_progress" {
		t.Fatalf("%s after a's implementation passed stands in %s (hold %+v) with status %q, want implementing, where b stands, with in_progress",
			root.Key, issue.Phase, issue.Hold, issue.Status)
	}
	if writes := statusWrites(t, pool, root.Key); len(writes) != 1 {
		t.Fatalf("the status writes of %s = %+v, want the one of in_progress and no needs_review: b still implements", root.Key, writes)
	}
}

// A move of the one task of a plan of one writes the issue in the phase its task puts it in, with
// that phase's Dispatch status, as a move of one task of several does: with task a, `implementer
// reviewer`, at its review with the issue's pull request #42, a's review that requests changes
// takes a back to its implementer and writes the issue in implementing with the status in_progress,
// over the needs_review it showed, in one row; and a's implementation that passes takes a to its
// review and writes the issue in reviewing with needs_review, in one row more.
//
// It is the twin of TestAWriteOfAViewWritesTheIssuesDerivedPhase on a plan of one task: the same
// move, the same derived phase and one status row for each move.
func TestAMoveOfThePlansOneTaskWritesTheIssueInItsTasksPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	root.Status = "needs_review"
	seedIssue(t, pool, root)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})

	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(1))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil || issue.Status != "in_progress" {
		t.Fatalf("%s after a's review requested changes stands in %s (hold %+v) with status %q, want implementing with in_progress", root.Key, issue.Phase, issue.Hold, issue.Status)
	}
	if writes := statusWrites(t, pool, root.Key); len(writes) != 1 || writes[0].Status != "in_progress" {
		t.Fatalf("the status writes of %s = %+v, want the one of in_progress", root.Key, writes)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil || issue.Status != "needs_review" {
		t.Fatalf("%s after a's implementation passed stands in %s (hold %+v) with status %q, want reviewing with needs_review", root.Key, issue.Phase, issue.Hold, issue.Status)
	}
	if writes := statusWrites(t, pool, root.Key); len(writes) != 2 || writes[1].Status != "needs_review" {
		t.Fatalf("the status writes of %s = %+v, want in_progress and then needs_review", root.Key, writes)
	}
}

// A conflict of task b is classified at b's testing step, including a hold from that step, even
// while task a keeps the aggregate issue in implementing. The daemon's head-check read uses that
// same standing. No task-view issue copy is needed for either decision.
// Tasks a and b run independently; task c needs both and waits to merge their work.
func TestAConflictUsesItsTasksStandingWhenAnotherTaskIsEarlier(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "testing"
		if held {
			name = "held from testing"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := readsAfter(conflictConfirmWait)
			root := stepRoot(t, pool, phase.Admitted)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
				planTask{id: "b", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-2", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			var bBranch string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				if _, err := records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a")); err != nil {
					return err
				}
				var err error
				bBranch, err = records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "b"))
				return err
			})
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1},
				agentClaim(t, root.Key, "implementer"), record.RunEntry{Entry: 1}, stepClock, true)
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2},
				agentClaim(t, root.Key, "tester"), record.RunEntry{Entry: 1}, stepClock, true)
			if held {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "b"), record.HoldEscalated)
				})
			}
			standAsRows(t, pool, root.Key)
			if at := issuePhase(t, pool); at != phase.Implementing {
				t.Fatalf("the aggregate phase = %s, want implementing from task a", at)
			}
			pr := record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
				Branch: bBranch, Base: "main", HeadSHA: conflictHead, ConflictingHead: conflictHead, Failing: []string{}}
			seedPR(t, pool, pr)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				at, hold, line, ok, err := StandingOfPullRequest(ctx, engine.store, tx, pr)
				if err != nil {
					return err
				}
				want := phase.Testing
				if held {
					want = phase.Held
				}
				if !ok || at != want || (hold != nil) != held || (held && hold.From != phase.Testing) {
					t.Fatalf("the pull request's task stands in %s with %+v (%t), want %s from its testing step", at, hold, ok, want)
				}
				if classify.ConflictReadsHeadChecks(at, hold, line, nil, pr) {
					t.Fatal("the testing round requested head checks, want it to continue without them")
				}
				return nil
			})
			applyRefusingNothing(t, pool, engine, conflictingRead(&record.BaseRules{Strict: true}))
			if got := ownTaskPullRequest(t, pool, "b").MergeForward; got != nil {
				t.Fatalf("the conflict asked for %+v, want no merge while task b's testing round stands", got)
			}
			pr.MergeForward = &record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer,
				Phase: phase.Testing, Why: record.ConflictRequiresCurrent, AskedAt: firstConflictRead}
			seedPR(t, pool, pr)
			onTask(t, pool, engine, root.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return engine.mergeForwardOnEntry(ctx, tx, s)
			})
			if got := ownTaskPullRequest(t, pool, "b").MergeForward; got == nil || !got.Withdrawn {
				t.Fatalf("the testing entry kept %+v, want the implementer's earlier ask withdrawn", got)
			}
		})
	}
}
