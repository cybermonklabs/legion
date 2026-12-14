package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// ownersStop is the stop_task of task of issue by the architect of LEGION-208, the tree's root, as
// the route hands it to the workflow (api's stopTask): at the generation of issue, the record the
// route read.
func ownersStop(t *testing.T, issue record.Issue, task string) intake.TaskStopped {
	t.Helper()
	return intake.TaskStopped{Issue: issue.Key, Task: task, By: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)), Generation: issue.Generation}
}

// stopsBy is the reason a task stopped by its owner keeps, and the reason its step's process is
// stopped with.
const stopsBy = "task a of LEGION-208 was stopped by its owner"

// The owner's stop_task of a task that is not done, on an issue of no experiment's group (in the
// group default every stop is refused, plan_experiment_test.go), stops it where it stands, in one
// transaction: the task is stopped with its reason and keeps its place, writing no Dispatch
// status, the record of the running step ends stopped, and the process of the step's role is
// stopped with its session kept (step_stop, whose source is the daemon's). The caller
// is answered by its own call, and the architect the issue's notices reach is told in a
// task-stopped notice that names who stopped the task (the daemon's notice executor publishes it
// only to an architect that is not the one that stopped it). A merge GitHub still lands on a task
// stopped at its merge puts the issue in `verifying`, where its close waits for its checks, as it
// does an upgraded default task held from merging. A stopped task whose issue then leaves the
// workflow is left, and keeps why it was stopped. An upgraded issue whose owner gave no plan has
// only the default task, so a stop of another task changes nothing. A stop of a member of a
// lingering tree, whose phase and running task the linger keeps, also changes nothing.
func TestStopTaskStopsTheStep(t *testing.T) {
	t.Parallel()
	t.Run("at testing", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		statuses := len(issueOutboxOf(t, pool, root.Key, string(record.OutboxKindDispatchStatus)))
		stop := ownersStop(t, root, "a")

		if result := applyFacts(t, pool, engine)("stop", stop); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}

		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != stopsBy ||
			task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
			t.Fatalf("task a is %s (%q) at %+v, want stopped at step 2 with the reason %q", task.State, task.StoppedReason, task.Place, stopsBy)
		}
		if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 1 || stops[0].Role != claim.RoleTester ||
			stops[0].Generation != root.Generation || stops[0].Reason != stopsBy {
			t.Fatalf("the step stops = %+v, want one of the tester naming why", stops)
		}
		if suspends := superviseRowsOf(t, pool, root.Key, "suspend"); len(suspends) != 0 {
			t.Fatalf("the stop wrote the suspends %+v, want none: a stopped task's issue stays in the workflow", suspends)
		}
		if got := len(issueOutboxOf(t, pool, root.Key, string(record.OutboxKindDispatchStatus))); got != statuses {
			t.Fatalf("the stop wrote %d Dispatch status rows, want none", got-statuses)
		}
		writes := stepWrites(t, pool, root.Key)
		if end := writes[len(writes)-1]; !isEnd(end) || end.Role != "tester" || resultOf(end) != "stopped" || end.ReturnedTo != nil {
			t.Fatalf("the last step record write = %+v (result %q), want the tester's end, stopped", end, resultOf(end))
		}
		notices := noticesOf(t, pool, root.Key, "task-stopped")
		want := record.Notice{Kind: "task-stopped", Role: claim.RoleTester, Phase: phase.Testing, StoppedBy: stop.By,
			Reason: stopsBy + ", the architect legion-legion-legion-208-architect"}
		if len(notices) != 1 || !reflect.DeepEqual(notices[0], want) {
			t.Fatalf("the task-stopped notices = %+v, want the one %+v", notices, want)
		}

		// A stop of a task already stopped changes nothing, and is no refusal (on an issue of no
		// group; in the group default every stop is refused first).
		before := standingOf(t, pool, engine, root.Key, true)
		if result := applyFacts(t, pool, engine)("stop-again", stop); result.Refusal != nil {
			t.Fatalf("the owner's second stop was refused: %+v", result.Refusal)
		}
		if after := standingOf(t, pool, engine, root.Key, true); after.outbox != before.outbox || after.issue.Phase != before.issue.Phase ||
			!reflect.DeepEqual(after.task, before.task) {
			t.Fatalf("the second stop changed %s:\n before %+v\n after  %+v", root.Key, before, after)
		}

		// The stranded report passes over the tester's claim the stop suspended: the daemon
		// suspended it, and no rule resumes a stopped task's step. The same claim an operator
		// suspended is listed, since only the operator's resume runs it again.
		for _, tc := range []struct {
			by       supervise.SuspendSource
			stranded int
		}{{supervise.SuspendedByDaemon, 0}, {supervise.SuspendedByOperator, 1}} {
			tester := supervise.Claim{Token: claim.Token(treeRoleToken(t, root.Key, claim.RoleTester)), Project: "legion", Tree: root.Key, Issue: root.Key,
				Role: claim.RoleTester, Generation: root.Generation, State: supervise.StateSuspended, SuspendedBy: tc.by, Session: "ses-tester"}
			var got []supervise.Claim
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				got, err = Stranded(ctx, tx, engine.store, "LEGION", nil, []supervise.Claim{tester}, nil, stepClock.Add(time.Hour))
				return err
			})

			if len(got) != tc.stranded {
				t.Fatalf("the stranded report over the tester suspended by %s lists %v, want %d", tc.by, got, tc.stranded)
			}
		}
	})

	t.Run("at accepting the owner's own step stops no process", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "acceptance:owner")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})

		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}

		if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 0 {
			t.Fatalf("the step stops = %+v, want none: the owner's own step runs no process of Legion's", stops)
		}
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 3}) {
			t.Fatalf("task a is %s at %+v, want stopped at step 3", task.State, task.Place)
		}
	})

	// A stop before the task's first step, while its issue stands at admitted, which its tree's
	// architect works: no step runs, so no process is stopped, and the architect's claim is never
	// suspended; the notice names the architect and admitted, as a stop at accepting names the
	// owner's own step.
	t.Run("at admitted no step runs and no claim is stopped", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		stop := ownersStop(t, root, "a")

		if result := applyFacts(t, pool, engine)("stop", stop); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}

		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != stopsBy || task.Place != (record.TaskPlace{}) {
			t.Fatalf("task a is %s (%q) at %+v, want stopped at no act with the reason %q", task.State, task.StoppedReason, task.Place, stopsBy)
		}
		for _, op := range []string{"step_stop", "suspend"} {
			if rows := superviseRowsOf(t, pool, root.Key, op); len(rows) != 0 {
				t.Fatalf("the stop wrote the %s rows %+v, want none: no step runs at admitted, and the architect's claim is not the step's", op, rows)
			}
		}
		notices := noticesOf(t, pool, root.Key, "task-stopped")
		want := record.Notice{Kind: "task-stopped", Role: claim.RoleArchitect, Phase: phase.Admitted, StoppedBy: stop.By,
			Reason: stopsBy + ", the architect legion-legion-legion-208-architect"}
		if len(notices) != 1 || !reflect.DeepEqual(notices[0], want) {
			t.Fatalf("the task-stopped notices = %+v, want the one %+v", notices, want)
		}
	})

	t.Run("at merging the merger stops, and a merge GitHub still lands takes the issue into verifying, as it takes an upgraded default plan's hold", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
		move(t, pool, engine, root.Key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
		apply := applyFacts(t, pool, engine)

		if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
		if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 1 || stops[0].Role != claim.RoleMerger {
			t.Fatalf("the step stops = %+v, want one of the merger", stops)
		}

		if result := apply("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"}); result.Refusal != nil {
			t.Fatalf("the merge was refused: %+v", result.Refusal)
		}
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Verifying || issue.Hold != nil {
			t.Fatalf("%s stands in %s (hold %+v) after its merge, want verifying: its close waits for its checks", root.Key, issue.Phase, issue.Hold)
		}
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskDone {
			t.Fatalf("task a is %s after its issue's merge, want done", task.State)
		}
		// The stop ended the merger's run; the merge ends it no second time.
		var ends []string
		for _, write := range stepWrites(t, pool, root.Key) {
			if isEnd(write) && write.Role == "merger" {
				ends = append(ends, resultOf(write))
			}
		}
		if !reflect.DeepEqual(ends, []string{"stopped"}) {
			t.Fatalf("the merger's step record ends %v, want the one end of the stop, stopped", ends)
		}

		// The twin: an older issue held from merging by a failed merger receives the default
		// plan at the upgrade. Its merge takes it into verifying too: a hold from merging awaits
		// that merge (awaitsMerge), so the architect is told no "not merging".
		unplanned := migratedPool(t)
		held := stepRoot(t, unplanned, phase.Held)
		held.Hold = &record.Hold{From: phase.Merging}
		seedAt(t, unplanned, held, phase.Held)
		rollForwardWithoutPlan(t, unplanned, held.Key)

		if result := applyFacts(t, unplanned, engine)("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"}); result.Refusal != nil {
			t.Fatalf("the merge of the upgraded issue's default task was refused: %+v", result.Refusal)
		}
		if issue := issueOf(t, unplanned, engine, held.Key); issue.Phase != phase.Verifying || issue.Hold != nil {
			t.Fatalf("%s on the upgraded default plan stands in %s (hold %+v) after its merge, want verifying", held.Key, issue.Phase, issue.Hold)
		}
		if notices := noticesOf(t, unplanned, held.Key, "pr-merged"); len(notices) != 0 {
			t.Fatalf("the pr-merged notices = %+v, want none: the merge was taken from the hold from merging", notices)
		}
	})

	t.Run("a task the owner's plan or the upgraded default plan does not hold changes nothing", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		planned := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, planned.Key, planned.Generation, "implementer", "tester")
		move(t, pool, engine, planned.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		apply := applyFacts(t, pool, engine)
		for _, tc := range []struct {
			name    string
			fact    intake.TaskStopped
			planned bool
			want    *intake.Refusal
		}{
			{"a task the plan does not hold", ownersStop(t, planned, "b"), true, intake.TaskNotFound(planned.Key, "b", []string{"a"})},
		} {
			before := standingOf(t, pool, engine, planned.Key, tc.planned)
			result := apply(tc.name, tc.fact)
			if result.Refusal == nil || result.Refusal.Status != tc.want.Status || result.Refusal.Code != tc.want.Code || result.Refusal.Message != tc.want.Message {
				t.Fatalf("%s = %+v, want %+v", tc.name, result.Refusal, tc.want)
			}
			if after := standingOf(t, pool, engine, planned.Key, tc.planned); after.outbox != before.outbox || after.issue.Phase != before.issue.Phase || !reflect.DeepEqual(after.task, before.task) {
				t.Fatalf("%s changed %s:\n before %+v\n after  %+v", tc.name, planned.Key, before, after)
			}
		}

		unplanned := migratedPool(t)
		root := stepRoot(t, unplanned, phase.Testing)
		seedAt(t, unplanned, root, phase.Testing)
		rollForwardWithoutPlan(t, unplanned, root.Key)
		before := standingOf(t, unplanned, engine, root.Key, true)
		result := applyFacts(t, unplanned, engine)("stop", ownersStop(t, root, "a"))
		if want := intake.TaskNotFound(root.Key, "a", []string{"default"}); result.Refusal == nil || result.Refusal.Code != want.Code || result.Refusal.Message != want.Message {
			t.Fatalf("the stop of an absent task on the upgraded default plan = %+v, want %+v", result.Refusal, want)
		}
		if after := standingOf(t, unplanned, engine, root.Key, true); after.outbox != before.outbox || after.issue.Phase != phase.Testing || after.issue.Hold != nil || !reflect.DeepEqual(after.task, before.task) {
			t.Fatalf("the refused stop changed %s:\n before %+v\n after  %+v", root.Key, before, after)
		}
	})

	t.Run("a stop of a member of a lingering tree changes nothing", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		member := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
		seedStepsPlan(t, pool, member.Key, member.Generation, "implementer", "tester")
		firstStep(t, pool, engine, member.Key)
		// The root's leave as done begins the tree's linger (beginLinger), which writes the root
		// done and keeps the member's phase and its running task.
		leaveAs(t, pool, engine, root.Key, "done")
		before := standingOf(t, pool, engine, member.Key, true)
		result := applyFacts(t, pool, engine)("stop", ownersStop(t, member, "a"))
		want := "the tree LEGION-208 is lingering after it left the workflow, so the owner's stop of task a of LEGION-209 changed nothing"
		if result.Refusal == nil || result.Refusal.Code != "TREE_LINGERING" || result.Refusal.Message != want {
			t.Fatalf("the stop in a lingering tree = %+v, want TREE_LINGERING %q", result.Refusal, want)
		}
		if after := standingOf(t, pool, engine, member.Key, true); after.outbox != before.outbox || after.issue.Phase != before.issue.Phase || !reflect.DeepEqual(after.task, before.task) {
			t.Fatalf("the refused stop changed %s:\n before %+v\n after  %+v", member.Key, before, after)
		}
	})

	t.Run("a stopped task whose issue leaves the workflow is left and keeps why it was stopped", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}
		leave := func(pool *pgxpool.Pool, key string) {
			t.Helper()
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				return engine.leave(ctx, tx, *issue, "backlog", "a test")
			})

		}
		leave(pool, root.Key)
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskLeft || task.StoppedReason != stopsBy ||
			task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
			t.Fatalf("task a after its issue left = %s (%q) at %+v, want left at step 1 with the reason %q", task.State, task.StoppedReason, task.Place, stopsBy)
		}

		// The twin: an older issue receives the default plan at the upgrade, and its task leaves
		// the workflow with it.
		unplanned := migratedPool(t)
		bare := stepRoot(t, unplanned, phase.Implementing)
		seedAt(t, unplanned, bare, phase.Implementing)
		rollForwardWithoutPlan(t, unplanned, bare.Key)
		leave(unplanned, bare.Key)
		applyInTx(t, unplanned, engine, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := engine.store.Plan(ctx, tx, bare.Key, bare.Generation)
			if err == nil && (stored == nil || len(stored.Tasks) != 1 || stored.Tasks[0].Task != "default" || stored.Tasks[0].State != record.TaskLeft) {
				t.Errorf("the upgraded issue has the plan %+v after it left, want its default task left", stored)
			}
			return err
		})

		if issue := issueOf(t, unplanned, engine, bare.Key); issue.Phase != phase.Done || issue.LingerUntil == nil {
			t.Fatalf("%s on the upgraded default plan stands in %s (linger %v) after it left, want done and lingering", bare.Key, issue.Phase, issue.LingerUntil)
		}
	})

	// A task that is done, or that left the workflow with its issue before it was done, has
	// nothing left to stop: each stop is refused with its own text before the store's stop, which
	// refuses both states itself and would fail the whole fact, and changes nothing. A child's
	// leave lingers no tree, so its stop would reach the store's stop; a root's leave lingers its
	// tree, and the task's own state is still what the refusal says, not the linger.
	t.Run("a task that is done and a task that left are refused and change nothing", func(t *testing.T) {
		leave := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, status string) {
			t.Helper()
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				return engine.leave(ctx, tx, *issue, status, "a test")
			})

		}
		const doneText = "is done, so nothing of it is left to stop. This stop changed nothing."
		const leftText = "left the workflow with its issue before it was done, so nothing of it is left to stop. This stop changed nothing."
		for _, tc := range []struct {
			name, key, status string
			state             record.TaskState
			want              string
		}{
			{name: "a child's task that is done", key: "LEGION-209", status: "done", state: record.TaskDone, want: "task a of LEGION-209 " + doneText},
			{name: "a child's task that left the workflow with its issue", key: "LEGION-209", status: "backlog", state: record.TaskLeft, want: "task a of LEGION-209 " + leftText},
			{name: "a root's task that left the workflow with its issue", key: "LEGION-208", status: "backlog", state: record.TaskLeft, want: "task a of LEGION-208 " + leftText},
		} {
			t.Run(tc.name, func(t *testing.T) {
				pool := migratedPool(t)
				engine := returnEngine()
				root := stepRoot(t, pool, phase.Admitted)
				issue := root
				if tc.key != root.Key {
					issue = stepChild(t, pool, tc.key, phase.Admitted, nil)
				}
				seedStepsPlan(t, pool, issue.Key, issue.Generation, "implementer")
				move(t, pool, engine, issue.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
				leave(t, pool, engine, issue.Key, tc.status)
				if task := taskOf(t, pool, engine, issue.Key); task.State != tc.state {
					t.Fatalf("task a of %s is %s before the stop, want %s", issue.Key, task.State, tc.state)
				}
				before := standingOf(t, pool, engine, issue.Key, true)
				result := applyFacts(t, pool, engine)("stop", ownersStop(t, issue, "a"))
				if result.Refusal == nil || result.Refusal.Status != 409 || result.Refusal.Code != "TASK_DONE" || result.Refusal.Message != tc.want {
					t.Fatalf("the stop of %s = %+v, want 409 TASK_DONE %q", tc.name, result.Refusal, tc.want)
				}
				if after := standingOf(t, pool, engine, issue.Key, true); after.outbox != before.outbox || !reflect.DeepEqual(after.issue, before.issue) || !reflect.DeepEqual(after.task, before.task) {
					t.Fatalf("the refused stop changed %s:\n before %+v\n after  %+v", issue.Key, before, after)
				}
			})
		}
	})
}

// The owner's stop of one task of a plan of several is a state of that task, never a hold: of
// tasks a (`implementer:a`) and b (`implementer:b reviewer`), and c, which needs both, the first
// step starts a and b. The owner stops a: b's step runs on, a's agent impl-a is stopped, and
// nothing holds the issue or a task of it, neither while b implements nor once b is in review.
//
// The fault it catches is a stop that holds its task (its control: record.TaskStanding reading a
// stopped task as held, under which a stands held and HeldTasks names it).
func TestAnOwnersStopOfOneTaskHoldsNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)

	mustTake(t, "the owner's stop of a", applyFacts(t, pool, engine)("stop-a", ownersStop(t, root, "a")))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 1 || stops[0].Claim != agentClaim(t, root.Key, "impl-a") {
		t.Fatalf("the step stops of %s = %+v, want the one of a's agent impl-a", root.Key, stops)
	}
	holdsNothing := func(when string, at phase.Phase) {
		t.Helper()
		issue := issueOf(t, pool, engine, root.Key)
		if issue.Phase != at || issue.Hold != nil {
			t.Fatalf("%s %s stands in %s (hold %+v), want %s, where b runs, and no hold", root.Key, when, issue.Phase, issue.Hold, at)
		}
		stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
		if held := record.HeldTasks(issue, stored); len(held) != 0 {
			t.Fatalf("the held tasks of %s %s = %+v, want none: a stop holds no task", root.Key, when, held)
		}
		a, _ := stored.TaskOf("a")
		if stands, hold := record.StandingOfTask(issue, a, record.Line(stored.Steps["a"], false)); stands != phase.Implementing || hold != nil {
			t.Fatalf("the stopped task a of %s %s stands in %s (hold %+v), want implementing, its place, with no hold", root.Key, when, stands, hold)
		}
	}
	holdsNothing("after a's stop", phase.Implementing)

	seedTaskPRs(t, pool, root.Key, "b")
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	holdsNothing("once b's implementation passed", phase.Reviewing)
}

// A stopped task stands at its place and works there no more: no act of its owner moves it. Task a
// of `implementer acceptance:owner reviewer` stands at its owner's acceptance, step 2, when its
// owner stops it. The owner's sign_off, naming a or naming no task, is refused 409
// TASK_NOT_AT_PHASE, and so is its move back to implementing, naming no task, which actScopeWith
// refuses before the table. Each changes nothing: a stays stopped at step 2, and no start is
// queued. A person's request for changes on a stopped task's pull request
// (TestAStoppedTasksPullRequestMovesNoTaskAndItsMergeIsTheIssuesMerge) meets the same rule in
// transition.
//
// The fault it catches is a stopped task read as working at its place's phase (its control:
// actScopeWith without its test of the task's state, under which both sign-offs are taken, their
// mark written, and nothing refuses them).
func TestAStoppedTaskWorksAtNoAct(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code string
		fact func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) intake.Fact
	}{
		{"the owner's sign-off naming the task", "TASK_NOT_AT_PHASE", func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) intake.Fact {
			signOff := rootsSignOff(t, pool, engine, key)
			signOff.Task = "a"
			return signOff
		}},
		{"the owner's sign-off naming no task", "TASK_NOT_AT_PHASE", func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) intake.Fact {
			return rootsSignOff(t, pool, engine, key)
		}},
		{"the owner's move back to implementing", "TASK_NOT_AT_PHASE", func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) intake.Fact {
			return rootsMoveBack(t, pool, engine, key, phase.Implementing, "the widget is wrong")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "acceptance:owner", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(2))
			apply := applyFacts(t, pool, engine)
			mustTake(t, "the owner's stop", apply("stop", ownersStop(t, issueOf(t, pool, engine, root.Key), "a")))
			mark := lastOutboxID(t, pool)

			result := apply("act", tc.fact(t, pool, engine, root.Key))

			if result.Refusal == nil || tc.code != "" && result.Refusal.Code != tc.code {
				t.Fatalf("%s on the stopped task = %+v, want it refused (code %q)", tc.name, result.Refusal, tc.code)
			}
			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.Place != stepPlace(2) {
				t.Fatalf("task a after %s = %s at %+v, want stopped at step 2", tc.name, task.State, task.Place)
			}
			if starts := startsSince(t, pool, root.Key, mark); len(starts) != 0 {
				t.Fatalf("%s queued the starts %+v, want none", tc.name, starts)
			}
		})
	}
}

// A stopped task's round tells nobody: no fact about its pull request reads a review round of it.
// LEGION-208 stands in reviewing on the default plan, its reviewer's round waiting on GitHub's
// read of the head, when its owner stops the task. The reviewer's approval and GitHub's draft
// answer for that head then leave the task stopped at its step and queue no review-stuck notice to
// the architect and no "the round you approved is stuck" message to the stopped reviewer, whose
// process the stop ended. The twin is TestAnApprovalOnADraftHeadGitHubLaterReportsCleanMovesOnAndTellsOnce,
// the same facts on a running task, which tell both once.
//
// The fault it catches is a round read for a stopped task at its place's phase (its control:
// settleReview without its test of the task's state, under which the draft answer writes the
// notice and the message).
func TestAStoppedTasksRoundTellsNobody(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedMergeStateRound(t, pool, record.MergeStateUnread)
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "the owner's stop", apply("stop", ownersStop(t, issueOf(t, pool, engine, "LEGION-208"), plan.DefaultTask)))
	stopped := taskOf(t, pool, engine, "LEGION-208")

	apply("approve", intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: reviewBody("ship it", headOne)})
	apply("draft", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: headOne,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft})

	if task := taskOf(t, pool, engine, "LEGION-208"); task.State != record.TaskStopped || task.Place != stopped.Place {
		t.Fatalf("the task after the approval and the draft read = %s at %+v, want stopped at %+v", task.State, task.Place, stopped.Place)
	}
	if told := reviewStuckNotices(t, pool); len(told) != 0 {
		t.Fatalf("review-stuck notices %+v, want none: a stopped task's round is read by nobody", told)
	}
	if messages := stuckRoleMessages(t, pool); len(messages) != 0 {
		t.Fatalf("stuck messages to the reviewer %v, want none: its process the stop ended", messages)
	}
}

// A stopped task's review round, merge-state conflict and held completion tell nobody. Each case
// stops the default task of LEGION-208 after its step's work is recorded, then sends what would
// tell or ask on a running task:
//   - its reviewer's technical handoff at a conflicting head, and GitHub's reads of that conflict
//     with the required check unpassed: no merge forward is asked, no conflict is told to the
//     reviewer's claim, and no checks-red or review-stuck notice is written (mergeability records
//     the read and goes no further for a stopped task);
//   - a task stopped at implementing, and the reads that confirm a conflict of its head: no merge
//     forward is asked of the implementer and no conflict is told (mergeability);
//   - the same handoff, and the entry sweeps past the deadline of its wait for GitHub's answer: no
//     review-stuck notice (finishDeferredReview);
//   - its implementer's completion held for its pull request, that pull request opened at another
//     head while the task ran (told once), and then a push to a third head: no second
//     pull-request-missing notice (heldImplementationReady).
//
// A later version that starts the task again tells the conflict at its place, and asks GitHub's
// merge state anew where a read decides a conflict there, which a read at the implementer's step
// does (restartTask, readConflictAgain;
// TestARestartReadsAgainAConflictNoOneDecidedWhileTheTaskWasStopped).
//
// The twins are TestDeferredTechnicalReviewWithNoMergeTellsTheArchitect,
// TestDeferredTechnicalReviewWaitExpiresWithoutGitHub and
// TestAHeldCompletionIsToldWhenItsPullRequestStandsAtAnotherHead, the same facts on a running task.
// The fault it catches is a stopped task's round, conflict or held completion read at its place's
// phase (its controls: mergeability without its test of the task's state fails the first two
// cases, finishDeferredReview without it the third, and heldImplementationReady without it the
// fourth).
func TestAStoppedTasksRoundAndHeldCompletionTellNobody(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	stop := func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
		t.Helper()
		mustTake(t, "the owner's stop", applyFacts(t, pool, engine)("stop", ownersStop(t, issueOf(t, pool, engine, key), plan.DefaultTask)))
	}
	technicalHandoff := func(t *testing.T, pool *pgxpool.Pool, engine *Engine) {
		t.Helper()
		applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
			Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "technical review finished", Commit: conflictHead,
			HandoffRecord: "review-1", HandoffVersion: 1})
	}
	t.Run("a conflict read after a technical handoff", func(t *testing.T) {
		t.Parallel()
		pr := settledGreen()
		pr.ConflictingHead = conflictHead
		pool := seedConflictIssue(t, phase.Reviewing, "needs_review", pr)
		engine := readsAfter(time.Minute)
		engine.cfg.ReadMergeState = func(PullRequestKey) {}
		technicalHandoff(t, pool, engine)
		stop(t, pool, engine)
		for _, elapsed := range []time.Duration{2 * time.Minute, 3 * time.Minute, 4 * time.Minute} {
			applyRefusingNothing(t, pool, readsAfter(elapsed), conflictingRead(&record.BaseRules{Required: []string{"ci"}}))
		}
		if ask, owed := record.OwedMergeForward(recordedPR(t, pool, key), storedIssue(t, pool, key), nil, phase.Reviewing); owed {
			t.Fatalf("the merge forward owed after the reads = %+v, want none for a stopped task", ask)
		}
		if red, stuck := capNotices(t, pool, "checks-red"), capNotices(t, pool, "review-stuck"); red != 0 || stuck != 0 {
			t.Fatalf("checks-red notices %d and review-stuck notices %d, want none", red, stuck)
		}
		if notice := recordedPR(t, pool, key).ConflictNotice; notice != nil {
			t.Fatalf("the conflict was told to %+v, want no one: the reviewer's task is stopped", notice)
		}
	})
	t.Run("a confirmed conflict of a task stopped at implementing", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen())
		stop(t, pool, readsAfter(-time.Minute))
		confirmsConflict(t, pool, nil)
		if ask := recordedPR(t, pool, key).MergeForward; ask != nil {
			t.Fatalf("the merge forward asked after the confirming reads = %+v, want none for a stopped task", ask)
		}
		if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
			t.Fatalf("merge-forward messages %+v, want none: the implementer's task is stopped", messages)
		}
		if notice := recordedPR(t, pool, key).ConflictNotice; notice != nil {
			t.Fatalf("the conflict was told to %+v, want no one: the implementer's task is stopped", notice)
		}
	})
	t.Run("the deadline of a deferred review", func(t *testing.T) {
		t.Parallel()
		pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{ConflictingHead: conflictHead})
		engine := readsAfter(time.Minute)
		engine.cfg.ReadMergeState = func(PullRequestKey) {}
		technicalHandoff(t, pool, engine)
		stop(t, pool, engine)
		bound := time.Minute + classify.NullMergeableTellAfter
		for _, at := range []time.Duration{bound, bound + time.Minute} {
			applyRefusingNothing(t, pool, readsAfter(at), intake.EntrySweep{})
		}
		if got := capNotices(t, pool, "review-stuck"); got != 0 {
			t.Fatalf("review-stuck notices after the sweeps past the deadline = %d, want none", got)
		}
	})
	t.Run("a push to another head after the pull request a held completion waits on was told", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		seedAt(t, pool, record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key, Project: "LEGION",
			Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
		seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleImplementer, Claim: "implement-claim", HandoffCommit: "handoff"})
		engine := testEngine(config.DesignGateRootIssues, nil)
		opened := time.Date(2026, 10, 26, 19, 30, 0, 0, time.UTC)
		applyRefusingNothing(t, pool, engine, intake.PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
			HeadSHA: "pushed", UpdatedAt: opened})
		told := func() int { return capNotices(t, pool, "pull-request-missing") }
		if got := told(); got != 1 {
			t.Fatalf("the premise: after #42 opened at another head while the task ran the architect was told pull-request-missing %d times, want once", got)
		}
		stop(t, pool, engine)
		applyRefusingNothing(t, pool, engine, intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
			Before: "pushed", HeadSHA: "later", UpdatedAt: opened.Add(time.Minute)})
		if got := told(); got != 1 {
			t.Fatalf("after the stop and a push to a third head the architect was told pull-request-missing %d times, want the one before the stop", got)
		}
	})
}
