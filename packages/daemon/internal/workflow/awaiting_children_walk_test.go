package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func waitsOnItsChild(t *testing.T, pool *pgxpool.Pool, engine *Engine, words ...string) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, words...)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil {
		t.Fatalf("%s after the implementer's completion stands in %s holding %+v, want awaiting_children", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	return waiting
}

func returnsFromChildren(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	mirrorChild(t, pool, cwChild, key, "done", 2)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		return engine.ReturnFromChildren(ctx, tx, *issue)
	})
}

func TestAReturnOnAWalkWithNoTesterStartsTheReviewer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	waiting := waitsOnItsChild(t, pool, engine, "implementer", "reviewer")
	if waiting.ChildrenWait.Start != phase.Reviewing {
		t.Fatalf("%s holds the start of %s, want reviewing", waiting.Key, waiting.ChildrenWait.Start)
	}
	told := noticesOfKind(t, pool, waiting.Key, AwaitingChildrenNoticeKind)
	if len(told) != 1 || !strings.Contains(told[0].Reason, "goes back to the start it held by itself, on a task") {
		t.Fatalf("the awaiting-children notices = %+v, want one that says the parent goes back to the start it held", told)
	}
	refused := applyFacts(t, pool, engine)("stop", ownersStop(t, waiting, "a"))
	refusedWith(t, refused, waitingOnChildren, "goes back to reviewing, the start it holds, by itself")
	testers := len(roleStartsOf(t, pool, waiting.Key, claim.RoleTester))

	returnsFromChildren(t, pool, engine, waiting.Key)

	assertWalksAt(t, pool, engine, waiting.Key, phase.Reviewing, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	if got := len(roleStartsOf(t, pool, waiting.Key, claim.RoleTester)); got != testers {
		t.Fatalf("the return started the tester %d times, want never: the walk holds no testing step", got-testers)
	}
	reviewers := roleStartsOf(t, pool, waiting.Key, claim.RoleReviewer)
	if len(reviewers) != 1 || reviewers[0].Phase != phase.Reviewing {
		t.Fatalf("the reviewer's starts = %+v, want one of reviewing", reviewers)
	}
	for _, want := range []string{
		waiting.Key + " goes back from awaiting_children now that no Dispatch child of it is open, and starts reviewing, the start it held, " +
			"since no round before the wait ran on a base that carries its children's merges.",
		"The held start of reviewing was for this: " + waiting.ChildrenWait.Reason,
	} {
		if !strings.Contains(reviewers[0].Task, want) {
			t.Fatalf("the reviewer's task %q does not say %q", reviewers[0].Task, want)
		}
	}
}

func TestAReturnToAStartItsWalkHoldsNoPlaceOfIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := cwSeedParentOn(t, pool, cwParent, phase.Reviewing, 42, func() {
		seedStepsPlan(t, pool, cwParent, 1, "implementer", "reviewer")
	})
	root.SetChildrenWait(&record.ChildrenWait{Start: phase.Planning, Task: "Plan the parent.", Reason: "its child was open", Since: cwAt})

	err := tryInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.ReturnFromChildren(ctx, tx, root)
	})
	if err == nil {
		t.Fatalf("the return of %s holding planning on `implementer reviewer` answered no error, want it refused", root.Key)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(2))
	assertOutboxKinds(t, pool, []string{})
}

func TestAReturnFromChildrenToAStepOfAPlanRoleStartsThatRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	cwSeedWaitingOn(t, pool, cwParent, phase.Reviewing, func() {
		seedStepsAt(t, pool, cwParent, 1, 3, map[string]string{string(deploymentChecker): "testing"}, "implementer", string(deploymentChecker), "reviewer")
	})
	seedPhase(t, pool, record.PhaseRow{Issue: cwParent, Role: deploymentChecker, Claim: "checker-claim", HandoffCommit: "head", Verdict: "pass", Summary: "All clear."})

	returnsFromChildren(t, pool, engine, cwParent)

	assertWalksAt(t, pool, engine, cwParent, phase.Step, stepPlace(2))
	if got := workerAt(t, pool, engine, cwParent, phase.Step); got != deploymentChecker {
		t.Fatalf("the running role after the return = %q, want the checker", got)
	}
	starts := roleStartsOf(t, pool, cwParent, deploymentChecker)
	if len(starts) != 1 || starts[0].Phase != phase.Step {
		t.Fatalf("the checker's starts = %+v, want one, of step", starts)
	}
	if want := cwParent + " goes back from awaiting_children now that no Dispatch child of it is open, and starts the checker's step in place of the start of reviewing it held"; !strings.Contains(starts[0].Task, want) {
		t.Fatalf("the checker's task %q does not say %q", starts[0].Task, want)
	}
	if row := roleRowOf(t, pool, engine, cwParent, deploymentChecker); row.HandoffCommit != "" || row.Verdict != "" || row.Summary != "" {
		t.Fatalf("the checker's phases row = %+v, want the handoff of its last round cleared", row)
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		if others := roleStartsOf(t, pool, cwParent, role); len(others) != 0 {
			t.Fatalf("the return started the %s %+v, want nobody but the checker", role, others)
		}
	}
	if told := noticesOfKind(t, pool, cwParent, AwaitingChildrenNoticeKind); len(told) != 0 {
		t.Fatalf("the awaiting-children notices = %+v, want none: the return started the step's worker", told)
	}
}

func TestAStopOfAWaitingParentsTaskIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	waiting := waitsOnItsChild(t, pool, engine, "implementer", "tester")
	outbox := outboxRowsOf(t, pool, waiting.Key)

	result := applyFacts(t, pool, engine)("stop", ownersStop(t, waiting, "a"))

	message := refusedWith(t, result, waitingOnChildren, cwChild+" (todo)")
	for _, want := range []string{
		"It stands in no phase that stop_task acts on, so this stop_task changed nothing",
		"goes back to testing, the start it holds, by itself",
		record.StatusNotTakenYet + " " + record.EndChildRule,
	} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal %q does not say %q", message, want)
		}
	}
	assertWalksAt(t, pool, engine, waiting.Key, phase.AwaitingChildren, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	if got := outboxRowsOf(t, pool, waiting.Key); got != outbox {
		t.Fatalf("the refused stop wrote %d outbox rows, want none", got-outbox)
	}
}

func TestARestartUnderAnOpenChildWaitsOnTheChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stoppedAtTesting(t, pool, engine)
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
	implementers, statuses := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer)), len(statusWrites(t, pool, root.Key))

	if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
		t.Fatalf("the todo was refused: %+v", result.Refusal)
	}

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.Hold != nil || waiting.ChildrenWait == nil ||
		waiting.ChildrenWait.Start != phase.Implementing || !strings.Contains(waiting.ChildrenWait.Task, restartedBy) {
		t.Fatalf("%s after the todo stands in %s (hold %+v) holding %+v, want awaiting_children holding implementing on a task that holds %q",
			root.Key, waiting.Phase, waiting.Hold, waiting.ChildrenWait, restartedBy)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.StoppedReason != "" ||
		task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
		t.Fatalf("task a after the todo is %s (%q) at %+v, want running at step 1 with no stop reason", task.State, task.StoppedReason, task.Place)
	}
	if got := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer)); got != implementers {
		t.Fatalf("the todo started the implementer %d times, want never while the child is open", got-implementers)
	}
	if got := statusWrites(t, pool, root.Key)[statuses:]; len(got) != 1 || got[0] != record.OrdinaryStatusWrite("in_progress", "todo", "") {
		t.Fatalf("the todo queued the status writes %+v, want the one of awaiting_children over the todo Dispatch shows", got)
	}
	if told := noticesOfKind(t, pool, root.Key, AwaitingChildrenNoticeKind); len(told) != 1 || told[0].Phase != phase.Testing ||
		!strings.Contains(told[0].Reason, "holding the start of implementing: the issue was set to todo while its task was stopped.") {
		t.Fatalf("the awaiting-children notices = %+v, want one of the restart held, from testing", told)
	}

	returnsFromChildren(t, pool, engine, root.Key)

	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	started := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(started) != implementers+1 || !strings.Contains(started[len(started)-1].Task, restartedBy) {
		t.Fatalf("the implementer's starts = %+v, want one more, on the task the restart held, which holds %q", started, restartedBy)
	}
}

func TestAnOpenChildHoldsTheStartOfAPlanRoleStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	waiting := waitsOnItsChild(t, pool, engine, "implementer", "checker")
	if waiting.ChildrenWait.Start != phase.Step {
		t.Fatalf("%s holds the start of %s, want step", waiting.Key, waiting.ChildrenWait.Start)
	}
	assertWalksAt(t, pool, engine, waiting.Key, phase.AwaitingChildren, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	if starts := roleStartsOf(t, pool, waiting.Key, "checker"); len(starts) != 0 {
		t.Fatalf("the checker's starts during the wait = %+v, want none", starts)
	}

	returnsFromChildren(t, pool, engine, waiting.Key)

	assertWalksAt(t, pool, engine, waiting.Key, phase.Step, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	if starts := roleStartsOf(t, pool, waiting.Key, "checker"); len(starts) != 1 || starts[0].Phase != phase.Step {
		t.Fatalf("the checker's starts after the return = %+v, want one of step", starts)
	}
}

func TestAParentAtAPlanRoleStepWaitsForAnOpenChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Step, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)

	move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Reviewing ||
		!strings.Contains(waiting.ChildrenWait.Reason, "the checker completed step") {
		t.Fatalf("%s after the checker's pass stands in %s holding %+v, want awaiting_children holding reviewing for the checker's completion",
			root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer); len(starts) != 0 {
		t.Fatalf("the reviewer's starts during the wait = %+v, want none", starts)
	}
}

// The awaiting-children notice of a step that an open child holds the next start of carries what
// the phase-finished notice it takes the place of would have: the step's summary and, for a step
// that is no testing step, its pass or fail under the key verdict, as the release before queues
// it. A testing step's carries no verdict: the tester's, and that of a role the issue's plan
// defines with the type testing (checker, testRoleTypes). Each plan role's step ends once by the
// engine's own move and once by its completion, which the workflow core moves (awaitChildren) and
// its adapter tells. The held start's cause names the step's completion, as that release's does. A
// notice that dropped critic's verdict, kept it under another key, or kept a testing step's fails
// the first check; a cause that names the verdict in place of the completion fails the second.
func TestTheAwaitingChildrenNoticeTellsTheVerdictOfEveryStepButATestingStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		role     claim.Role
		trigger  TriggerKind
		from     phase.Phase
		complete bool
		verdict  any
	}{
		{name: "critic, by the engine's move", role: "critic", trigger: TriggerStepPassed, from: phase.Step, verdict: "pass"},
		{name: "critic, by its completion", role: "critic", from: phase.Step, complete: true, verdict: "pass"},
		{name: "checker, by the engine's move", role: "checker", trigger: TriggerStepPassed, from: phase.Step},
		{name: "checker, by its completion", role: "checker", from: phase.Step, complete: true},
		{name: "the tester, by the engine's move", role: claim.RoleTester, trigger: TriggerTesterPassed, from: phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", string(tc.role), "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			if tc.complete {
				stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			} else {
				move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			}
			if at := issueOf(t, pool, engine, root.Key).Phase; at != tc.from {
				t.Fatalf("%s after the implementer's completion stands in %s, want %s", root.Key, at, tc.from)
			}
			mirrorChild(t, pool, cwChild, root.Key, "todo", 1)

			if tc.complete {
				stepVerdict(t, pool, engine, root.Key, tc.role, "pass", "All clear.")
			} else {
				move(t, pool, engine, root.Key, tc.trigger, record.TaskPlace{}, record.PhaseRow{Issue: root.Key, Role: tc.role, Summary: "All clear.", Verdict: "pass"})
			}

			var told []map[string]any
			for _, row := range issueOutboxOf(t, pool, root.Key, string(record.OutboxKindNotice)) {
				var keys map[string]any
				if err := json.Unmarshal(row.payload, &keys); err != nil {
					t.Fatalf("decode notice %s: %v", row.payload, err)
				}
				if keys["kind"] == string(AwaitingChildrenNoticeKind) {
					told = append(told, keys)
				}
			}
			if len(told) != 1 {
				t.Fatalf("awaiting-children notices of %s = %v, want one", root.Key, told)
			}
			if notice := told[0]; notice["phase"] != string(tc.from) || notice["summary"] != "All clear." || notice["verdict"] != tc.verdict || notice["step_verdict"] != nil {
				t.Fatalf("the awaiting-children notice = %v, want the %s's step, its summary and the verdict %v under the key verdict", notice, tc.role, tc.verdict)
			}
			cause := fmt.Sprintf("the %s completed %s, while", tc.role, tc.from)
			if waiting := issueOf(t, pool, engine, root.Key); waiting.ChildrenWait == nil || !strings.HasPrefix(waiting.ChildrenWait.Reason, cause) {
				t.Fatalf("the held start of %s = %+v, want it for the %s's completion of %s", root.Key, waiting.ChildrenWait, tc.role, tc.from)
			}
		})
	}
}

func TestAWaitAtAPlanRoleStepNamesTheStepItGoesBackTo(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker", "linter")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Step, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	mirrorChild(t, pool, cwChild, root.Key, "todo", 1)

	move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})

	waiting := issueOf(t, pool, engine, root.Key)
	if waiting.Phase != phase.AwaitingChildren || waiting.ChildrenWait == nil || waiting.ChildrenWait.Start != phase.Step {
		t.Fatalf("%s after the checker's pass stands in %s holding %+v, want awaiting_children holding step", root.Key, waiting.Phase, waiting.ChildrenWait)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.AwaitingChildren, record.TaskPlace{Kind: record.PlaceStep, Position: 3})
	var returns childrenReturn
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		s, err := firstScope(ctx, tx, engine, waiting)
		returns = s.walk.childrenReturn(waiting.ChildrenWait.Start)
		return err
	})
	const checkerStep, linterStep = "the checker's step", "the linter's step"
	linter := waitStart{Place: record.TaskPlace{Kind: record.PlaceStep, Position: 3}, At: phase.Step, Role: "linter"}
	checker := waitStart{Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}, At: phase.Step, Role: "checker"}
	if returns.Held != linter || returns.Back != checker || !returns.Past || !returns.moves() {
		t.Fatalf("the wait's return = %+v, moving %t; want the linter's step 3 held and the checker's step 2 gone back to, past the implementer's, at another place",
			returns, returns.moves())
	}
	if held, back := returns.Held.named(), returns.Back.named(); held != linterStep || back != checkerStep {
		t.Fatalf("the held start is named %q and the start gone back to %q, want %q and %q", held, back, linterStep, checkerStep)
	}
	backFirst := func(what, text, part string) {
		t.Helper()
		back, held := strings.Index(part, checkerStep), strings.Index(part, linterStep)
		if !strings.Contains(text, part) || back < 0 || held < 0 || back > held {
			t.Fatalf("%s %q; want it to carry %q, which names %q (at %d) before %q (at %d)", what, text, part, checkerStep, back, linterStep, held)
		}
	}

	clause := returnClause(returns)
	told := noticesOfKind(t, pool, root.Key, AwaitingChildrenNoticeKind)
	if !strings.Contains(clause, checkerStep) || len(told) != 1 || !strings.Contains(told[0].Reason, clause) {
		t.Fatalf("the awaiting-children notices = %+v; want one whose reason carries the return clause %q, which names %s", told, clause, checkerStep)
	}
	refusal := refusedWith(t, applyFacts(t, pool, engine)("stop", ownersStop(t, waiting, "a")), waitingOnChildren, checkerStep, linterStep)
	backFirst("the refusal of stop_task", refusal, goesBack(returns))

	returnsFromChildren(t, pool, engine, root.Key)

	assertWalksAt(t, pool, engine, root.Key, phase.Step, record.TaskPlace{Kind: record.PlaceStep, Position: 2})
	checkers := roleStartsOf(t, pool, root.Key, "checker")
	if len(checkers) == 0 || checkers[len(checkers)-1].Phase != phase.Step {
		t.Fatalf("the checker's starts after the return = %+v; want the last of step", checkers)
	}
	backFirst("the checker's return task", checkers[len(checkers)-1].Task, returnStarts(returns))
}
