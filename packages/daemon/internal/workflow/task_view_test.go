package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

type planTask struct {
	id     string
	steps  []string
	agents []claim.Agent
	needs  []string
	state  record.TaskState
	place  record.TaskPlace
	joins  bool
	passed string
	joined string
}

func seedTasks(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, tasks ...planTask) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	roles := plan.BuiltinRoles()
	var rows []record.PlanTask
	var steps []record.PlanStep
	for _, task := range tasks {
		row := record.PlanTask{Issue: key, Generation: generation, Task: task.id, PlanVersion: 1, BlockText: "Do " + task.id + ".",
			Needs: task.needs, State: task.state, Place: task.place, PassedHead: task.passed, JoinedHead: task.joined}
		if task.state == record.TaskStopped {
			row.StoppedReason = "the owner stopped it"
		}
		if task.joins {
			row.StepWait, row.WaitedStart = record.StepWaitJoin, firstStartKept
		}
		rows = append(rows, row)
		for i, word := range task.steps {
			role, agentKey, joined := stepWord(word)
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task.id, Position: i + 1, Role: role, AgentKey: agentKey,
				Type: seedTypeOf(roles, role), Agent: task.agents[i], Together: joined})
		}
	}
	ordered := needsFirst(rows)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := t.Context(), record.NewStore()
		run, err := records.RunRetro(ctx, tx, key, generation)
		if err != nil {
			return err
		}
		if run != nil && run.TaskAttestations {
			nameHeads(ordered, steps)
		}
		if err := recordtest.PutPlan(ctx, tx, records, v, ordered, steps); err != nil {
			return err
		}
		return records.PutPlanRoles(ctx, tx, key, generation, v.Version, planRolesOf(key, generation, v.Version, steps, nil))
	})
	standAsRows(t, pool, key)
}

func nameHeads(rows []record.PlanTask, steps []record.PlanStep) {
	first := true
	for i := range rows {
		row := &rows[i]
		if row.PassedHead == "" && pastItsPass(*row, steps) {
			row.PassedHead = "head-" + row.Task
		}
		if !row.Place.Started() {
			continue
		}
		joins := !first || len(row.Needs) > 0
		first = false
		if joins && row.StepWait != record.StepWaitJoin && row.PassedHead == "" && row.JoinedHead == "" {
			row.JoinedHead = "head-" + row.Task
		}
	}
}

func pastItsPass(task record.PlanTask, steps []record.PlanStep) bool {
	if task.State.StepsPassed() || task.Place.Started() && task.Place.Kind != record.PlaceStep {
		return true
	}
	var own []record.PlanStep
	for _, step := range steps {
		if step.Task == task.Task {
			own = append(own, step)
		}
	}
	last, implements := record.StepOfPlace(own, record.TaskPlace{Kind: record.PlaceRetro})
	return implements && task.Place.Kind == record.PlaceStep && task.Place.Position > last.Position
}

var firstStartKept = record.WaitedStart{StepWaitFrom: phase.Admitted, StartFirst: true}

func needsFirst(rows []record.PlanTask) []record.PlanTask {
	placed := map[string]bool{}
	unplaced := func(need string) bool {
		return !placed[need] && slices.ContainsFunc(rows, func(row record.PlanTask) bool { return row.Task == need })
	}
	ordered := make([]record.PlanTask, 0, len(rows))
	for len(ordered) < len(rows) {
		next := slices.IndexFunc(rows, func(row record.PlanTask) bool {
			return !placed[row.Task] && !slices.ContainsFunc(row.Needs, unplaced)
		})
		if next < 0 {
			for _, row := range rows {
				if !placed[row.Task] {
					ordered = append(ordered, row)
				}
			}
			return ordered
		}
		placed[rows[next].Task] = true
		ordered = append(ordered, rows[next])
	}
	return ordered
}

func stepWord(word string) (role, key string, together bool) {
	together = strings.HasPrefix(word, plan.JoinMark)
	role, key, _ = strings.Cut(strings.TrimPrefix(word, plan.JoinMark), ":")
	return role, key, together
}

func seedTypeOf(roles map[string]plan.RoleDef, role string) plan.Type {
	if def, ok := roles[role]; ok {
		return def.Type
	}
	return testRoleTypes[role]
}

func onTask(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, act func(ctx context.Context, tx pgx.Tx, s TaskScope) error) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the store holds no %s", key)
		}
		s, err := engine.scopeOf(ctx, tx, *issue, task)
		if err != nil {
			return err
		}
		return act(ctx, tx, s)
	})
}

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

func taskMoves(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, trigger TriggerKind, reason string) {
	t.Helper()
	taskMovesRaw(t, pool, engine, key, task, trigger, reason)
	joinsEnd(t, pool, engine, key)
}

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

func assertTask(t *testing.T, tasks map[string]record.PlanTask, task string, state record.TaskState, place record.TaskPlace) {
	t.Helper()
	got, ok := tasks[task]
	if !ok || got.State != state || got.Place != place {
		t.Fatalf("task %s is %s at %+v (held by the plan: %t), want %s at %+v", task, got.State, got.Place, ok, state, place)
	}
}

func TestATasksOwnPassStartsItsNeedsBeforeAttestedCompletion(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskRunning, place: stepPlace(2),
			passed: "head-a"},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a"}, state: record.TaskWaiting})
	pool, engine, root := f.pool, f.engine, f.issue
	deliverStart(t, pool, root.Key, "a", claim.RoleReviewer)
	mustTake(t, "A's completed review", f.complete("a", claim.RoleReviewer, "reviewer", "", "a-reviewed"))

	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: "head-a"}
		if err := engine.store.PutPhase(ctx, tx, row); err != nil {
			return err
		}
		pr, err := engine.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return err
		}
		pulls, err := engine.roundPullsOn(ctx, tx, s, pr)
		if err != nil {
			return err
		}
		moved, err := engine.settleRound(ctx, tx, s, row, pulls, round{}, "the reviewer")
		if err != nil {
			return err
		}
		if !moved {
			t.Fatal("A's approved last step did not pass")
		}
		stored, err := engine.store.Plan(ctx, tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		tasks := tasksIn(stored)
		assertTask(t, tasks, "a", record.TaskPassed, stepPlace(2))
		assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitJoin)
		queued, err := engine.store.TaskBranchQueued(ctx, tx, root.Key, root.Generation, "c", tasks["c"].JoinAttempt)
		if err != nil {
			return err
		}
		if !queued {
			t.Fatal("A's pass did not queue C's join in its own transaction")
		}
		evidence, err := engine.store.Attestations(ctx, tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		if _, attested := evidenceOf(evidence, "a", "c", 1); attested {
			t.Fatal("C attested A before its first step started")
		}
		return nil
	})
	seedTaskPR(t, pool, root.Key, "c", 45)

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskPassed, stepPlace(2))
	assertNothingStarted(t, pool, root.Key, "c", stepPlace(1))
	if starts := startsOfTask(t, pool, root.Key, claim.RoleTester, "c"); len(starts) != 0 {
		t.Fatalf("C's tester started before its join ended: %+v", starts)
	}
	proveTaskHead(t, pool, engine, root.Key, "a")
	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskPassed, stepPlace(2))

	joinEnds(t, pool, engine, root.Key, "c")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskPassed, stepPlace(2))
	assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitNone)
	if starts := startsOfTask(t, pool, root.Key, claim.RoleTester, "c"); len(starts) != 1 {
		t.Fatalf("C's tester starts after TaskJoined = %+v, want one", starts)
	}
	deliverStart(t, pool, root.Key, "c", claim.RoleTester)
	mustTake(t, "C's passing attestation of A", f.complete("c", claim.RoleTester, "tester", "pass", "c-tested-a"))

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	if starts, rows := retroStarts(t, pool, root.Key); starts != 0 || rows != 0 {
		t.Fatalf("the retro of %s counts %d starts on %d rows, want none: task a does not merge", root.Key, starts, rows)
	}
	if retro := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(retro) != 0 {
		t.Fatalf("the starts of the implementer in retro = %+v, want none: task a does not merge", retro)
	}
	assertTask(t, tasks, "c", record.TaskRunning, stepPlace(1))
	issue := issueOf(t, pool, engine, root.Key)
	if issue.Phase != phase.Testing || issue.Hold != nil || issue.Status == "done" || issue.Lingers() {
		t.Fatalf("%s after task a is done stands in %s (hold %+v), status %q, lingering %t; want testing, where task c waits for its final-head read, with no done and no linger",
			root.Key, issue.Phase, issue.Hold, issue.Status, issue.Lingers())
	}
	for _, write := range statusWrites(t, pool, root.Key) {
		if write.Status == "done" {
			t.Fatalf("the status writes of %s hold %+v, want no done: the issue goes on", root.Key, write)
		}
	}

	before := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a"))
	onTask(t, pool, engine, root.Key, "c", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		run, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleTester)
		if err != nil {
			return err
		}
		evidence, err := engine.store.Attestations(ctx, tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		passed, ok := evidenceOf(evidence, "a", "c", 1)
		if !ok {
			t.Fatal("C holds no attestation of A to fail: the case's premise")
		}
		attester, _ := s.plan.TaskOf("c")
		failed := passed
		failed.Entry, failed.Attempt, failed.Verdict, failed.Report = run.Entry.Entry, attester.JoinAttempt, "fail", "c-fails-a"
		if err := engine.store.PutAttestation(ctx, tx, failed); err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleTester)
		if err != nil {
			return err
		}
		return engine.returnAttested(ctx, tx, s, TriggerStepFailed, row)
	})
	if a := tasksOf(t, pool, engine, root.Key)["a"]; a.State != record.TaskDone || a.Place != stepPlace(2) {
		t.Errorf("task a returned after it was done: a done task cannot return; it stands %s at %+v, want %s at %+v",
			a.State, a.Place, record.TaskDone, stepPlace(2))
	}
	if after := len(startsOfTask(t, pool, root.Key, claim.RoleImplementer, "a")); after != before {
		t.Errorf("task a returned after it was done: a done task cannot return; its implementer's starts went from %d to %d", before, after)
	}
}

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
				Branch: taskBranch(t, pool, root.Key, "b"), Base: "main", HeadSHA: conflictHead, ConflictingHead: conflictHead, Failing: []string{}}
			seedPR(t, pool, pr)
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				at, hold, reviewerRuns, line, ok, err := StandingOfPullRequest(ctx, engine.store, tx, pr)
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
				if classify.ConflictReadsHeadChecks(at, hold, reviewerRuns, line, nil, pr) {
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
