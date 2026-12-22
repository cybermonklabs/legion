package workflow

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

func TestStoppedOwnerWithUnreadableEndGetsAnIndependentAttester(t *testing.T) {
	t.Parallel()
	pool := attestationPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedRunningPlan(t, pool, root.Key, root.Generation, 1, "implementer:owner", "tester:owner", "reviewer")
	const session = "owner-session"
	owner := claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect))
	seedRunClaim(t, pool, root.Key, claim.RoleArchitect, root.Generation, string(supervise.StateReady), "", session)
	ctx := t.Context()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := engine.store.MarkRunStarted(ctx, tx, root.Key, root.Generation, root.Tree, stepClock, true); err != nil {
			return err
		}
		open, err := engine.store.OpenRuns(ctx, tx, []string{root.Key})
		if err != nil {
			return err
		}
		for _, seeded := range open {
			if _, _, err := engine.store.EndRun(ctx, tx, seeded.Ref, ""); err != nil {
				return err
			}
		}
		run, err := engine.store.StartRun(ctx, tx, storedTaskID(t, tx, engine.store, root.Key, root.Generation, "a"), stepPlace(1),
			record.RunStart{Claim: owner, StartedAt: stepClock, OwnerImplementationBases: []string{headOne},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: StepID(root.Key, root.Generation, ref.Place(), ref.Starts()),
						Task: "a", Step: 1, Kind: record.PlaceStep, Generation: root.Generation, Role: "implementer",
						Type: "implementation", Agent: string(owner), StartedAt: new(stepClock)}
				}})
		if err != nil {
			return err
		}
		return engine.store.MarkOwnerStepTold(ctx, tx, run.Ref, record.OwnerTold{Launch: 1, Session: session})
	})
	assertAttestationRun(t, pool, root.Key, root.Generation)
	reads := 0
	engine.cfg.ReadOwnerImplementationBase = func(_ context.Context, _ ghrepo.Repository, _, _ string) (string, error) {
		reads++
		return "", errors.New("GitHub branch reader unavailable")
	}
	engine.cfg.CompareAttesterHistory = func(context.Context, ghrepo.Repository, record.AttesterHistory) (bool, error) {
		// No exact comparison can recover the stopped run's end.
		return false, nil
	}
	facts := testpg.ForProject(pool)
	stop, err := intake.ApplyFact(ctx, facts, "api", "stop-unreadable-owner", ownersStop(t, root, "a"), engine, admissionStub{})
	if err != nil || stop.Refusal != nil || reads != 1 {
		t.Fatalf("the owner stop returned %+v, %v after %d branch reads; want successful stop after the failed read", stop, err, reads)
	}
	var reviewer claim.Agent
	err = intake.TransactSettling(ctx, facts, "prepare the stopped owner's test", nil, func(ctx context.Context, tx pgx.Tx, _ func(context.Context, pgx.Tx) error) error {
		scope, err := engine.scopeOf(ctx, tx, root, "a")
		if err != nil {
			return err
		}
		scope.walk.Place = stepPlace(2)
		pull := taskPull{row: &record.PullRequest{State: record.PullRequestOpen, HeadSHA: headTwo, Base: "main"}}
		if err := engine.assignIndependentAttester(ctx, tx, &scope, &pull, record.OwnerImplementationReport{}); err != nil {
			return err
		}
		step, _ := scope.walk.stepAt(scope.walk.Place)
		reviewer = step.IndependentAgent
		return nil
	})
	if err != nil || reviewer == "" {
		t.Fatalf("attester after the unreadable owner stop = %q, %v; want an independent tester", reviewer, err)
	}
}

// The owner's stop_task of a task that is not done, on an issue of no experiment's group (in the
// group default every stop is refused, plan_experiment_test.go), stops it where it stands, in one
// transaction: the task is stopped with its reason and keeps its place, its issue is held from the
// phase of that place for the stopped task, keeping the slot of that phase and writing no Dispatch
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
func TestStopTaskHoldsTheIssueAndStopsTheStep(t *testing.T) {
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

		issue := issueOf(t, pool, engine, root.Key)
		if issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped, Since: new(stepClock)}) {
			t.Fatalf("%s stands in %s with hold %+v, want held from testing for the stopped task since %s", root.Key, issue.Phase, issue.Hold, stepClock)
		}
		if !record.KeepsSlot(issue) {
			t.Fatalf("%s held from testing keeps no slot, want the slot of testing kept", root.Key)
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
			t.Fatalf("the stop wrote %d Dispatch status rows, want none: held has no status", got-statuses)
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
		// suspended it, and no rule resumes a held issue's step. The same claim an operator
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

		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, &record.Hold{From: phase.Accepting, Reason: record.HoldTaskStopped, Since: new(stepClock)}) {
			t.Fatalf("%s stands in %s with hold %+v, want held from accepting for the stopped task since %s", root.Key, issue.Phase, issue.Hold, stepClock)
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

		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped, Since: new(stepClock)}) {
			t.Fatalf("%s stands in %s with hold %+v, want held from admitted for the stopped task since %s", root.Key, issue.Phase, issue.Hold, stepClock)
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
