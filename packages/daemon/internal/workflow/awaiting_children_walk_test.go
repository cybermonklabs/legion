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

// waitsOnItsChild walks LEGION-208, standing at admitted, through the plan of steps words to its
// first step, then files LEGION-209 under it open, and moves it out of implementing as the
// implementer's completion does: the move's start of the next step is held, so the root waits in
// awaiting_children holding it (dispatch://INFRA-3320 R9). It answers the root as the store holds
// it then.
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

// returnsFromChildren ends the wait of key's open child and takes key back from awaiting_children,
// as the admission pass does on the pass that finds its last open child gone, and ends the join of
// any task whose return queued one (joinsEnd).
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
	joinsEnd(t, pool, engine, key)
}

// A held start of testing, reviewing or accepting comes back as the first step of the issue's walk
// after the implementer's (record.ReturnStep, dispatch://INFRA-3320 R12). The plan `implementer
// reviewer` holds no testing step, so its held reviewing comes back as reviewing, the start it
// held: the task stays at step 2, where it stood through the wait, the reviewer is started, and
// nobody else, on the return's own task, which names the step it starts, the held start and its
// reason. The awaiting-children notice and a refusal over the wait say it goes back to reviewing,
// the start it holds. A return as testing whatever the walk holds would have no place to move the
// task to.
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

// A return refuses a held start whose phase has no place on the task's line. The plan and its
// reviewing task are valid; only the wait passed to ReturnFromChildren is inconsistent. Supplying
// that input directly reaches the defensive guard without asking the seed to certify it.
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

// A held reviewing that comes back on an open pull request returns to the first step of the walk
// after the implementer's (record.ReturnStep), and on the plan `implementer checker reviewer` that
// step is the checker's, a role the issue's plan defines, which runs as step. The return moves the
// task from the place of the held reviewing, step 3, to step 2, starts the checker there once, on
// the return's own task, and clears the handoff the checker reported for its last round, as a
// transition into its step clears it. Nobody else is started, and the architect is told nothing:
// the parent waits on no sign_off. The fault is a role read from the phase alone, which
// names none at step, so nothing would start and the architect would be told the walk holds no
// step after the implementer's.
func TestAReturnFromChildrenToAStepOfADeploymentRoleStartsThatRole(t *testing.T) {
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

// The owner's stop_task of a parent waiting in awaiting_children is refused WAITING_ON_CHILDREN,
// naming its open children and ending with the architect's levers over them, as its sign-off and
// its move back are (waitingRefusal, dispatch://INFRA-3320 R11), and writes nothing: no hold is
// from awaiting_children (issues_held_from_check), so the stop's hold could not stand there. The
// task keeps running at the place of the start the parent holds, and the outbox is as it was.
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

// A restart of a stopped task at its first step is a phase start like any other
// (dispatch://INFRA-3320 R9): a person's todo on a root held for its stopped task, with a Dispatch
// child of the root open, moves the task to step 1 and the root to awaiting_children holding the
// start of implementing, step 1's phase, with the task its worker would have been given, and
// starts nobody. Dispatch is written the status of awaiting_children over the todo, and the
// architect is told once. When the child is done the return starts the implementer on the task
// the restart held, which names why.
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

// A start of a step of a role the issue's plan defines is work before the retro, so an open child
// holds it as it holds the starts of planning through accepting (record.OpenChildHolds). The plan
// `implementer checker` moves on from the implementer's completion to the checker's step, whose
// start is held: the root waits in awaiting_children holding step at the checker's place, and no
// checker is started. The return once the child is done starts the checker there.
func TestAnOpenChildHoldsTheStartOfADeploymentStep(t *testing.T) {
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

// A parent that stands at a step of a role the issue's plan defines waits for an open child as a
// parent in any other worker phase does: the checker's pass would start the reviewer, and the
// open child holds that start, so the root waits in awaiting_children holding reviewing. The cause
// the held start keeps names the checker, the role whose step the move ended (Walk.endingRole).
func TestAParentAtADeploymentStepWaitsForAnOpenChild(t *testing.T) {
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

// Every role the issue's plan defines runs as the one phase step, so the texts of a wait name a
// start by its place and compare the held start's place with the return's (childrenReturn), not
// the phases they run as. The plan `implementer checker linter` moves on from the checker's pass
// to the linter's step 3, whose start an open child holds; the return takes that start back to the
// checker's step 2, the first step after the implementer's, which runs as step too. So the wait
// goes back to another place than the start it holds, and each text says so by the steps' roles:
// the architect's notice carries the return clause naming the checker's step, and a refused
// stop_task and the checker's return task each name both steps, the checker's, which the return
// goes back to, before the linter's, the start it holds. The names are the test's own: a text that
// swapped the two steps names the linter's step first, a comparison of the two phases reads the
// return as the held start itself, and a name of the phase alone names neither role.
func TestAWaitAtADeploymentStepNamesTheStepItGoesBackTo(t *testing.T) {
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
	// backFirst fails unless text carries part whole, and part, the words goesBack or returnStarts
	// wrote of the return, names the checker's step, which the return goes back to, before the
	// linter's, the start it holds.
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
