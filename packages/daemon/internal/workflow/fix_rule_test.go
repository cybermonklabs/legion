package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// fixHead is the head of LEGION-208's pull request #42 in these tests, and leftHead a head the
// pull request has left, at which Dispatch still publishes states.
const (
	fixHead  = headOne
	leftHead = headEarlier
)

// fixOf is fixes' line of fix n in state for check at fixHead, at place 1.
func fixOf(n int, state, check string) string {
	return fmt.Sprintf("%d %s %s@%s place 1", n, state, check, fixHead)
}

// failureOf is failures' line of check's failure at fixHead, gone to wentTo with fix.
func failureOf(check, wentTo string, fix int) string {
	return fmt.Sprintf("%s@%s %s %d", check, fixHead, wentTo, fix)
}

// settledFields are the fields the role message of the listener's settlement settledAt(fixHead, 1,
// "unit") carries, which is what this file reads of it: assertToldRows compares each row with its
// body left out (checks_red_test.go).
var settledFields = settledHead(fixHead, "build=succeeded", "unit=failed")

// fixChecks is the set of checks of LEGION-208 at every head of these tests: k-unit, which no CI
// job runs, and k-ci and k-ci2, which a CI job runs.
var fixChecks = []string{"k-unit", "k-ci", "k-ci2"}

// fixRig is LEGION-208 on the plan its owner gave, or on the project's default steps, its run
// marked as one that takes a fix (newFixRig), and every fact applied through engine.
type fixRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	serial int64
}

// newFixRig seeds LEGION-208 at admitted, its pull request #42 open at fixHead, on the plan whose
// one task's steps are words (none: the project's default steps), enables fixes unless the engine
// explicitly opts out, and starts its first step, which settles the run's mark (takeFirstPlan).
// It moves by each of moves: the tests stand past the testing step without deciding it.
func newFixRig(t *testing.T, engine *Engine, words []string, moves ...TriggerKind) *fixRig {
	t.Helper()
	if engine.cfg.FixesCI == nil {
		engine.cfg.FixesCI = new(true)
	}
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: statesRepo, Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: fixHead, Failing: []string{}})
	if len(words) > 0 {
		seedStepsPlan(t, pool, root.Key, root.Generation, words...)
	}
	firstStep(t, pool, engine, root.Key)
	// These cases exercise the retro-before-merge path of an existing run. The end-hold cases
	// for a new run explicitly select the incoming retro-beside-merge line before its last step.
	walksTodaysLine(t, pool, root.Key, root.Generation)
	for _, trigger := range moves {
		move(t, pool, engine, root.Key, trigger, record.TaskPlace{}, record.PhaseRow{})
	}
	return &fixRig{t: t, pool: pool, engine: engine}
}

// tested is the tester's completion of LEGION-208 at head, its test record naming serial as the
// serial of the check states it was written after, with the claim the tester's start wrote.
func (r *fixRig) tested(head string, serial int64) {
	r.t.Helper()
	row := roleRowOf(r.t, r.pool, r.engine, "LEGION-208", claim.RoleTester)
	result, err := intake.ApplyFact(context.Background(), r.pool, "api", fmt.Sprintf("tested-%s-%d", head, serial), intake.HandoffComplete{
		Generation: 1, Issue: "LEGION-208", Role: claim.RoleTester, Claim: row.Claim, Summary: "tested",
		Commit: head, HandoffRecord: "test-1", HandoffVersion: 1, StatesSerial: new(serial),
	}, r.engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the tester's completion: %+v, %v", result.Refusal, err)
	}
}

// reviewing is LEGION-208 on `implementer tester reviewer`, its reviewer at work.
func reviewing(t *testing.T) *fixRig {
	t.Helper()
	return newFixRig(t, returnEngine(), []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady, TriggerTesterPassed)
}

// fails applies one check.state_changed event at head for each of checks: a check a CI job runs,
// read no for a fail after its job ended with failure, beside fixChecks as the head's set.
func (r *fixRig) fails(head string, checks ...string) {
	r.t.Helper()
	for _, check := range checks {
		r.serial++
		applyStates(r.t, r.pool, r.engine, "LEGION-208", statesRepo, head, r.serial, ofSet(inCI(stateOf(check, "no", "fail", "ci"), "failure"), fixChecks...))
	}
}

// fixes is each fix of LEGION-208's task as `<fix> <state> <check>@<head> place <place>`, by number.
func (r *fixRig) fixes() []string {
	r.t.Helper()
	return outboxStrings(r.t, r.pool, `select fix || ' ' || state || ' ' || check_id || '@' || head || ' place ' || place
		from task_fixes where issue = $1 order by fix`, "LEGION-208")
}

// failures is each failure of a check at a head of LEGION-208's task as `<check>@<head> <went_to>
// <fix>`, by check and head.
func (r *fixRig) failures() []string {
	r.t.Helper()
	return outboxStrings(r.t, r.pool, `select check_id || '@' || head || ' ' || went_to || ' ' || fix
		from ci_failures where issue = $1 order by check_id, head`, "LEGION-208")
}

// jobReads is each read of a fix's failed job the outbox holds for LEGION-208, oldest first.
func (r *fixRig) jobReads() []record.FixJobRead {
	r.t.Helper()
	reads := []record.FixJobRead{}
	for _, row := range issueOutboxOf(r.t, r.pool, "LEGION-208", string(record.OutboxKindFixJobRead)) {
		var read record.FixJobRead
		if err := json.Unmarshal(row.payload, &read); err != nil {
			r.t.Fatalf("decode the job read %s: %v", row.payload, err)
		}
		reads = append(reads, read)
	}
	return reads
}

// told is the body of each role message the outbox holds for role of LEGION-208, oldest first.
func (r *fixRig) told(role claim.Role) []string {
	r.t.Helper()
	return outboxStrings(r.t, r.pool, fmt.Sprintf(`select payload->>'body' from outbox where kind = 'role_message' and issue = $1
		and payload->>'role' = '%s' order by id`, roleToken(r.t, role)), "LEGION-208")
}

// assertStrings fails unless got is want, what naming the list.
func assertStrings(t *testing.T, what string, got, want []string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %q, want %q", what, got, want)
	}
}

// oneJobRead is the read of fix 1's failed job for check at fixHead, of task.
func oneJobRead(task, check string) []record.FixJobRead {
	return []record.FixJobRead{{Generation: 1, Task: task, Fix: 1, Check: check, Head: fixHead}}
}

// assertToldOnceNaming fails unless messages is one message that names each of facts, what naming
// the messages.
func assertToldOnceNaming(t *testing.T, what string, messages []string, facts ...string) {
	t.Helper()
	if len(messages) != 1 {
		t.Fatalf("%s = %q, want one message", what, messages)
	}
	for _, fact := range facts {
		if !strings.Contains(messages[0], fact) {
			t.Fatalf("%s = %q, want it to name %q", what, messages[0], fact)
		}
	}
}

// A check that a CI job runs failing at the head while the review runs starts the task's first
// implementation step again as a fix: the fix reads its failed job first (state reading, at the
// implementer's place), the failure names it, and one read of the job is queued. Nothing is told
// to the implementer yet: the fix's task tells it. Its red is the rule taken out of the tail of
// every fact (applyAndFix): the same failure then starts nothing.
func TestAFailureWhileTheReviewRunsStartsAFix(t *testing.T) {
	t.Parallel()
	r := reviewing(t)
	r.fails(fixHead, "k-ci")
	assertPhase(t, r.pool, phase.Reviewing)
	assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
	assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "fix", 1)})
	if got := r.jobReads(); !reflect.DeepEqual(got, oneJobRead("a", "k-ci")) {
		t.Fatalf("the job reads = %+v, want %+v", got, oneJobRead("a", "k-ci"))
	}
	assertStrings(t, "the implementer's messages", r.told(claim.RoleImplementer), nil)
}

// A task that takes a fix gets one repair assignment of a failure, whichever of Dispatch's state
// event and the listener's settlement of the head comes first: the failure's row names fix 1, one
// fix reads its job, and once the read answers the fix starts with the failure in its task; no
// assignment row is written beside it. The settlement is reported to each of the reviewer, the
// implementer and the owner once, which assigns nothing, and the implementer gets no role message
// of the failure. Its reds are an assignment derived from the settlement's raw conclusion
// (reportRuns), which gives the implementer an assignment row beside the fix, a second repair; and
// the failed CI job told to a task that takes a fix as to any other (tellCIFailure), which gives
// the implementer that message beside the fix.
func TestAFixesCITaskGetsOneRepairAssignmentInBothOrders(t *testing.T) {
	t.Parallel()
	settle := func(r *fixRig) { applyRefusingNothing(r.t, r.pool, r.engine, settledAt(fixHead, 1, "unit")) }
	fail := func(r *fixRig) { r.fails(fixHead, "k-ci") }
	for _, order := range []struct {
		name          string
		first, second func(*fixRig)
	}{
		{"state first", fail, settle},
		{"settlement first", settle, fail},
	} {
		t.Run(order.name, func(t *testing.T) {
			r := reviewing(t)
			order.first(r)
			order.second(r)
			assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "fix", 1)})
			if got := r.jobReads(); !reflect.DeepEqual(got, oneJobRead("a", "k-ci")) {
				t.Fatalf("the job reads = %+v, want %+v", got, oneJobRead("a", "k-ci"))
			}
			r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
			assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "running", "k-ci")})
			if starts := r.fixStarts(); len(starts) != 1 || starts[0].Fix != 1 || starts[0].FixFrom != fixHead {
				t.Fatalf("the fix's starts = %+v, want one of fix 1 from %s", starts, fixHead)
			}
			assertStrings(t, "the assignments", r.assignments(), nil)
			assertStrings(t, "the reports' receivers", r.receivers(record.CINewsRuns), []string{"architect", "implementer", "reviewer"})
			assertStrings(t, "the implementer's messages", r.told(claim.RoleImplementer), nil)
		})
	}
}

// An issue with no plan its owner gave walks the project's default steps (Config.DefaultSteps),
// which its first step stores as its run's walk, and its run, marked as newFixRig marks every run
// of these tests, takes a fix as a run on its owner's plan does: a failure while its review runs
// starts a fix at the implementer's place, and the fix reads the check's job first.
func TestAnIssueOnTheDefaultStepsGetsAFix(t *testing.T) {
	t.Parallel()
	r := newFixRig(t, engineRunningByDefault(t, "implementer", "reviewer"), nil, TriggerImplementationReady)
	assertPhase(t, r.pool, phase.Reviewing)
	r.fails(fixHead, "k-ci")
	assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
	if got := r.jobReads(); !reflect.DeepEqual(got, oneJobRead("default", "k-ci")) {
		t.Fatalf("the job reads = %+v, want %+v", got, oneJobRead("default", "k-ci"))
	}
}

// A failure while the task's implementation step runs goes to that step: the failure is the
// implementer's, and the implementer gets one repair assignment for that step, naming the check,
// the head and how its job ended, and no role message of it; no fix starts. The same failure in a
// later event assigns nothing more, since its row says the implementer was given it.
func TestAFailureWhileTheImplementerRunsGoesToIt(t *testing.T) {
	t.Parallel()
	r := newFixRig(t, returnEngine(), []string{"implementer", "tester", "reviewer"})
	assertPhase(t, r.pool, phase.Implementing)
	r.fails(fixHead, "k-ci")
	assertStrings(t, "the fixes", r.fixes(), nil)
	assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "implementer", 0)})
	assigned := []string{"implementer " + r.stepReader(claim.RoleImplementer, phase.Implementing) + " k-ci@" + fixHead + " failure fix 0"}
	assertStrings(t, "the assignments", r.assignments(), assigned)
	assertStrings(t, "the implementer's messages", r.told(claim.RoleImplementer), nil)

	r.fails(fixHead, "k-ci")
	assertStrings(t, "the assignments after the same failure again", r.assignments(), assigned)
}

// A state at a head the pull request has left starts nothing and tells nobody: Dispatch keeps
// publishing states at a former head, and the fix is of the task's head alone. The control: the
// same failure at the head starts a fix.
func TestAFailureAtAFormerHeadStartsNothing(t *testing.T) {
	t.Parallel()
	r := reviewing(t)
	r.fails(leftHead, "k-ci")
	assertStrings(t, "the fixes after a failure at a former head", r.fixes(), nil)
	assertStrings(t, "the failures after a failure at a former head", r.failures(), nil)
	assertStrings(t, "the implementer's messages", r.told(claim.RoleImplementer), nil)

	r.fails(fixHead, "k-ci")
	assertStrings(t, "the fixes after the failure at the head", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
}

// A second check failing at the head while the fix reads its job joins that fix, never a second
// one: its failure names fix 1, one job is read, and the implementer is told nothing, since the
// fix's task names each failure it holds. Two failures the daemon holds at once start one fix
// holding both: their states are written to the store before any fact's rule reads them, and the
// next fact's rule finds both.
func TestASecondFailureAtTheHeadJoinsTheFixThatIsStarting(t *testing.T) {
	t.Parallel()
	t.Run("in a later event", func(t *testing.T) {
		r := reviewing(t)
		r.fails(fixHead, "k-ci")
		r.fails(fixHead, "k-ci2")
		assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
		assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "fix", 1), failureOf("k-ci2", "fix", 1)})
		if got := r.jobReads(); !reflect.DeepEqual(got, oneJobRead("a", "k-ci")) {
			t.Fatalf("the job reads = %+v, want %+v", got, oneJobRead("a", "k-ci"))
		}
		assertStrings(t, "the implementer's messages", r.told(claim.RoleImplementer), nil)
	})

	t.Run("in one pass", func(t *testing.T) {
		r := reviewing(t)
		seedRecord(t, r.pool, func(tx pgx.Tx) error {
			store := record.NewStore()
			if _, err := store.PutCheckSet(t.Context(), tx, "LEGION-208", statesRepo, fixHead, fixChecks, 1); err != nil {
				return err
			}
			for _, check := range []string{"k-ci", "k-ci2"} {
				if _, err := store.PutCheckState(t.Context(), tx, record.HeldCheckState{Issue: "LEGION-208", Repo: statesRepo, Head: fixHead, Check: check,
					State: "no", Reason: "fail", CICase: "failure", Roles: []string{"ci"}, Seq: 1}); err != nil {
					return err
				}
			}
			return nil
		})
		assertStrings(t, "the fixes before any rule read the two failures", r.fixes(), nil)
		r.fails(fixHead, "k-ci2")
		assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
		assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "fix", 1), failureOf("k-ci2", "fix", 1)})
	})
}

// runningAtTheEnd is LEGION-208's task held for its fix at its end: k-ci failed at fixHead while
// the review ran, the review approved, and fix 1 running.
func runningAtTheEnd(t *testing.T) *fixRig {
	t.Helper()
	r := reviewing(t)
	r.fails(fixHead, "k-ci")
	move(t, r.pool, r.engine, "LEGION-208", TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	held := issueOf(t, r.pool, r.engine, "LEGION-208")
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Retro, Reason: record.HoldForFix}
	seedIssue(t, r.pool, held)
	onStored(t, r.pool, r.engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		fix, err := r.engine.store.RunningFix(ctx, tx, issue.Key, issue.Generation, "a")
		if err != nil || fix == nil {
			return fmt.Errorf("the reading fix = %+v, %v", fix, err)
		}
		at := stepClock
		fix.State, fix.Entry, fix.StartedAt = record.FixRunning, 2, &at
		return r.engine.store.UpdateFix(ctx, tx, *fix)
	})
	return r
}

// A check failing at the head of a task held for its fix at its end joins the fix that runs:
// one fix holds both failures, the implementer gets one repair assignment of the new one for the
// fix it runs, and the issue read names the one fix that runs. Its red is the join taken out of the
// fix rule (fixFailure): the end's branch then starts a second fix, which the store refuses
// (record.ErrFixOpen), and the fact fails.
func TestASecondFailureAtTheEndJoinsTheRunningFix(t *testing.T) {
	t.Parallel()
	r := runningAtTheEnd(t)

	r.fails(fixHead, "k-ci2")

	assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "running", "k-ci")})
	assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "fix", 1), failureOf("k-ci2", "fix", 1)})
	assertStrings(t, "the assignments", r.assignments(), []string{"implementer fix-1@2 k-ci2@" + fixHead + " failure fix 1"})
	assertStrings(t, "the implementer's messages", r.told(claim.RoleImplementer), nil)
	if issue := issueOf(t, r.pool, r.engine, "LEGION-208"); issue.RunningFix != 1 {
		t.Fatalf("the issue read names running fix %d, want 1", issue.RunningFix)
	}
}

// A task with no implementation step takes no fix, and a check that a CI job runs that fails at
// its end stops it, as R7 stops a task with no step to return to (stopUnreturned): held for CI at
// its end, its check failing there in two events, the task stops at its retro with the failure as
// its reason, the failure is the owner's, and the owner is told once, by the stop's one
// task-stopped notice, which names the check, the head and the stop, and by no ci-failed notice. A
// later version of the plan that changes the task then starts it again at its first step
// (restartTask). Its red is the stop taken out of the end's branch (endFailure): the task then
// waits after its one ci-failed notice, held for its CI, neither stopped nor done.
func TestATaskWithNoImplementationStepStopsAtAFailedCheckAtItsEnd(t *testing.T) {
	t.Parallel()
	r := newFixRig(t, returnEngine(), []string{"tester", "reviewer"}, TriggerTesterPassed)
	r.ciRunsAtTheEnd()
	r.approves()
	r.assertEndHold(record.HoldForCI)

	r.fails(fixHead, "k-ci")
	r.fails(fixHead, "k-ci")

	assertStrings(t, "the fixes", r.fixes(), nil)
	assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "owner", 0)})
	r.assertStoppedAtItsCheck("k-ci")

	later := ownersPlan(t, "LEGION-208", 1, 3, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer"))
	later.Plan.ArtifactID = "plan-artifact"
	r.applyTaken("version 3", later)
	assertWalksAt(t, r.pool, r.engine, "LEGION-208", phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	if starts := roleStartsOf(t, r.pool, "LEGION-208", claim.RoleImplementer); len(starts) != 1 || starts[0].Phase != phase.Implementing {
		t.Fatalf("the implementer's starts after version 3 = %+v, want one in implementing: the task starts again at its first step", starts)
	}
}

// keptByTheImplementer is LEGION-208 on `implementer tester`, its implementer told of k-ci
// failing at fixHead (a row of the implementer's, written by hand where the task takes no fix),
// which completes at fixHead with no commit, and its tester's pass: the task reaches its end
// with k-ci failing there.
func keptByTheImplementer(t *testing.T, fixesCI bool) *fixRig {
	t.Helper()
	engine := returnEngine()
	engine.cfg.FixesCI = new(fixesCI)
	r := newFixRig(t, engine, []string{"implementer", "tester"})
	r.at(fixHead, noCIJob("k-unit"), ciPassing("k-ci2"))
	r.fails(fixHead, "k-ci")
	if !fixesCI {
		onStored(t, r.pool, r.engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			_, err := r.engine.store.PutCIFailure(ctx, tx, record.CIFailure{Issue: issue.Key, Generation: issue.Generation, Task: "a",
				Check: "k-ci", Head: fixHead, WentTo: record.CIFailureToImplementer, At: stepClock})
			return err
		})
	}
	assertStrings(t, "the failures before the end", r.failures(), []string{failureOf("k-ci", "implementer", 0)})
	r.moveFact(TriggerImplementationReady, "", record.PhaseRow{})
	r.moveFact(TriggerTesterPassed, "", record.PhaseRow{})
	return r
}

// A failure the implementer was told of and kept is acted on at the end: the task, which takes a
// fix, reaches its end with the check failing at the head, and in the same fact a fix starts for
// it and the failure's row takes its number, the hold for CI becoming the hold for the fix.
func TestAFailureTheImplementerKeptStartsAFixAtTheEnd(t *testing.T) {
	t.Parallel()
	r := keptByTheImplementer(t, true)

	assertStrings(t, "the fixes", r.fixes(), []string{fixOf(1, "reading", "k-ci")})
	assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "fix", 1)})
	r.assertEndHold(record.HoldForFix)
	if told := r.ciFailed(); len(told) != 0 {
		t.Fatalf("the ci-failed notices = %+v, want none: a fix took the failure", told)
	}
}

// The twin task, whose run takes no fix, with the same row of the implementer's: at its end no
// fix starts and nothing holds the task, so its retro starts, the failure stays the
// implementer's and its owner is told nothing. Its red is the gate taken out of retroHold: the
// task is then held for its CI, with no fix to end the hold.
func TestAFailureTheImplementerKeptStartsNoFixWithoutTheFlag(t *testing.T) {
	t.Parallel()
	r := keptByTheImplementer(t, false)

	assertStrings(t, "the fixes", r.fixes(), nil)
	r.assertRetroStarted()
	assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "implementer", 0)})
	if told := r.ciFailed(); len(told) != 0 {
		t.Fatalf("the ci-failed notices = %+v, want none: no end holds the run, so nothing tells its owner", told)
	}
}

// A failure while the planner runs, before the task's first implementation step, starts no fix
// and writes no failure: the implementation step's start names it.
func TestAFailureWhileThePlannerRunsStartsNoFix(t *testing.T) {
	t.Parallel()
	r := newFixRig(t, returnEngine(), []string{"planner", "implementer", "reviewer"})
	assertPhase(t, r.pool, phase.Planning)
	r.fails(fixHead, "k-ci")
	assertStrings(t, "the fixes", r.fixes(), nil)
	assertStrings(t, "the failures", r.failures(), nil)
	assertStrings(t, "the implementer's messages", r.told(claim.RoleImplementer), nil)
}

// A failure while the task stands at its retro goes to the merger, which reads GitHub: the
// failure names the merger, and nothing else happens. Each CI check passed at the head before the
// review's approval, so the task entered its retro; k-ci fails there afterwards.
func TestAFailureInTheRetroGoesToTheMerger(t *testing.T) {
	t.Parallel()
	r := newFixRig(t, returnEngine(), []string{"implementer", "reviewer"}, TriggerImplementationReady)
	r.at(fixHead, noCIJob("k-unit"), ciPassing("k-ci2"), ciPassing("k-ci"))
	r.move(TriggerReviewApproved, "", record.PhaseRow{})
	assertPhase(t, r.pool, phase.Retro)
	r.fails(fixHead, "k-ci")
	assertStrings(t, "the fixes", r.fixes(), nil)
	assertStrings(t, "the failures", r.failures(), []string{failureOf("k-ci", "merger", 0)})
	assertStrings(t, "the implementer's messages", r.told(claim.RoleImplementer), nil)
	assertStrings(t, "the merger's messages", r.told(claim.RoleMerger), nil)
}

// A failure while Legion runs the merge of a task with no implementation step starts no fix and
// stops nothing: the failure is the merger's, which decides (R13), and the task stands in its
// merge. On a task that takes a fix, the merger's return of the task then ends in the stop of a
// task with no step to return to (stopUnreturned), whether it names implementing, as the merger's
// prompt says, or a step of the task's line: the task stops at its merge, the issue is held from
// merging for the stop, the merger's process is stopped with its session kept (step_stop), no step
// starts, no return is counted, and the owner is told once, by the stop's one task-stopped notice
// from the merger, which names the merger's return and the stop. A task that takes no fix, as the
// release before ran it, moves as it did: the return to a step of its line returns there, one
// return counted, and a return to implementing, which its line does not hold, is refused. Its reds
// are the merger's move back taken as any move back, which refuses implementing and returns the
// task to its tester, and the stop taken for a task that takes no fix, which stops the unmarked
// task's return to its tester.
func TestTheMergersReturnOfATaskWithNoImplementationStepStopsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		takeFix bool
		to      phase.Phase
		want    string
	}{
		{"a task that takes a fix, sent back to implementing", true, phase.Implementing, "stops"},
		{"a task that takes a fix, sent back to its tester", true, phase.Testing, "stops"},
		{"a task that takes no fix, sent back to its tester", false, phase.Testing, "returns"},
		{"a task that takes no fix, sent back to implementing", false, phase.Implementing, "refused"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			engine := returnEngine()
			engine.cfg.FixesCI = new(row.takeFix)
			r := newFixRig(t, engine, []string{"tester", "reviewer"}, TriggerTesterPassed)
			r.at(fixHead, noCIJob("k-unit"), ciPassing("k-ci2"), ciPassing("k-ci"))
			r.move(TriggerReviewApproved, "", r.reviewerReported())
			assertPhase(t, r.pool, phase.Retro)
			r.move(TriggerRetroCompleted, "", record.PhaseRow{})
			assertPhase(t, r.pool, phase.Merging)

			r.fails(fixHead, "k-ci")

			assertStrings(t, "the fixes in the merge", r.fixes(), nil)
			assertStrings(t, "the failures in the merge", r.failures(), []string{failureOf("k-ci", "merger", 0)})
			assertWalksAt(t, r.pool, r.engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			if stopped := noticesOf(t, r.pool, "LEGION-208", "task-stopped"); len(stopped) != 0 {
				t.Fatalf("the task-stopped notices in the merge = %+v, want none: Legion does not stop the task at the failure", stopped)
			}
			testerStarts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleTester))

			back := intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleMerger, To: row.to, Reason: "k-ci fails at the head, and the change is the cause"}
			result := r.apply("merger-back", back)

			switch row.want {
			case "refused":
				if result.Refusal == nil || result.Refusal.Code != "BACKWARD_REFUSED" {
					t.Fatalf("the merger's move back to %s = %+v, want it refused BACKWARD_REFUSED: the task's line holds no %s", row.to, result, row.to)
				}
				assertWalksAt(t, r.pool, r.engine, "LEGION-208", phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			case "returns":
				if result.Refusal != nil {
					t.Fatalf("the merger's move back to %s was refused: %+v", row.to, result.Refusal)
				}
				assertWalksAt(t, r.pool, r.engine, "LEGION-208", phase.Testing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
				if got := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleTester)); got != testerStarts+1 {
					t.Fatalf("the merger's return started the tester %d times, want once", got-testerStarts)
				}
				if counts := r.counts(); counts.Pass != 1 {
					t.Fatalf("the task counts %+v after the return, want one return", counts)
				}
			default:
				if result.Refusal != nil {
					t.Fatalf("the merger's move back to %s was refused: %+v", row.to, result.Refusal)
				}
				r.assertStoppedFrom(phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, claim.RoleMerger, "merger")
				if got := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleTester)); got != testerStarts {
					t.Fatalf("the merger's return started the tester %d times, want none", got-testerStarts)
				}
				assertStrings(t, "the step_stops", r.stepStops(), []string{string(claim.RoleMerger)})
				if counts := r.counts(); counts.Pass != 0 {
					t.Fatalf("the task counts %+v after the stop, want no return", counts)
				}
				return
			}
			if stopped := noticesOf(t, r.pool, "LEGION-208", "task-stopped"); len(stopped) != 0 {
				t.Fatalf("the task-stopped notices = %+v, want none: a task that takes no fix moves as it did", stopped)
			}
		})
	}
}

// A task whose run is not marked as one that takes a fix (fixes_ci false, as the migration that adds
// the mark leaves every task it finds) takes no fix: a failure while its review runs writes no
// failure and starts no fix, and the listener's settlement tells the owner, the reviewer and the
// implementer, as it tells them of a task that takes no fix. The implementer also hears of the
// failed CI job from tellCIFailure, which tells a task that takes no fix.
func TestATaskOfTheReleaseBeforeStartsNoFix(t *testing.T) {
	t.Parallel()
	r := reviewing(t)
	r.releaseBefore()
	r.fails(fixHead, "k-ci")
	applyRefusingNothing(t, r.pool, r.engine, settledAt(fixHead, 1, "unit"))
	assertStrings(t, "the fixes", r.fixes(), nil)
	assertStrings(t, "the failures", r.failures(), nil)
	// The implementer hears of the failed CI job at the failure, by the fields of tellCIFailure's
	// message; the settlement then tells the architect, the reviewer and the implementer, each by
	// the fields its role message carries. assertToldRows reads no word of either body.
	settled := settledFields.to
	ciFailed := record.RoleMessage{Role: roleToken(t, claim.RoleImplementer), PullRequest: 42, Head: fixHead, Check: "k-ci", CICase: "failure"}
	assertToldRows(t, r.pool, "LEGION-208", []record.RoleMessage{
		ciFailed, settled(roleToken(t, claim.RoleArchitect)), settled(roleToken(t, claim.RoleReviewer)),
		settled(roleToken(t, claim.RoleImplementer)),
	})
}

// The fix rule runs at the tail of every fact of an issue, a review among them, which names the
// issue only through its pull request. The reviewer's approval of X moves a task with no
// implementation step, whose k-ci fails at X, into its retro, so the task is held there for its
// CI — no step of it can run as a fix — and in the same transaction the rule stops the task, its
// owner told once, by the stop's one task-stopped notice naming the check, X and the stop. The
// control is the state before the review: the failure alone, at such a task in reviewing, tells
// the owner nothing, stops nothing and starts no fix.
func TestAReviewThatHoldsATaskForItsCIStopsItAtOnce(t *testing.T) {
	t.Parallel()
	r := newFixRig(t, returnEngine(), []string{"tester", "reviewer"}, TriggerTesterPassed)
	seedClaimSession(t, r.pool, reviewClaim, "ses-reviewer")
	r.fails(fixHead, "k-ci")
	assertStrings(t, "the fixes", r.fixes(), nil)
	if told := r.ciFailed(); len(told) != 0 {
		t.Fatalf("the ci-failed notices before the review = %+v, want none", told)
	}
	assertPhase(t, r.pool, phase.Reviewing)

	r.reviewOf(1, "approved", fixHead)

	assertStrings(t, "the fixes after the review", r.fixes(), nil)
	r.assertStoppedAtItsCheck("k-ci")
}

// planningFix is LEGION-208 in reviewing on `planner implementer tester reviewer`, k-ci failed at
// fixHead and fix 1 running at the implementer's place, 2.
func planningFix(t *testing.T) *fixRig {
	t.Helper()
	r := newFixRig(t, returnEngine(), []string{"planner", "implementer", "tester", "reviewer"},
		TriggerPlannerCompleted, TriggerImplementationReady, TriggerTesterPassed)
	r.fails(fixHead, "k-ci")
	r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
	if fix := r.latestFix(); fix.State != record.FixRunning || fix.Place != 2 {
		t.Fatalf("the fix = %+v, want it running at place 2", fix)
	}
	return r
}

// assertFixEnded fails unless the latest fix of LEGION-208's task a ended with result at endHead,
// failed as failed says, returning to returnTo, its way not yet taken, and the issue read names no
// running fix.
func (r *fixRig) assertFixEnded(result string, endHead string, failed bool, returnTo int) record.TaskFix {
	r.t.Helper()
	fix := r.latestFix()
	if fix.State != record.FixEnded || fix.Result != result || fix.EndHead != endHead || fix.Failed != failed ||
		fix.ReturnTo != returnTo || fixWay(fix.Way) != wayPending || fix.EndedAt == nil {
		r.t.Fatalf("the fix = %+v, want it ended %s at %s, failed %v, returning to %d, its way not taken", fix, result, endHead, failed, returnTo)
	}
	if issue := issueOf(r.t, r.pool, r.engine, "LEGION-208"); issue.RunningFix != 0 {
		r.t.Fatalf("the issue read names running fix %d after the fix ended, want none", issue.RunningFix)
	}
	return fix
}

// apply applies fact as the event id, failing the test on an error, and answers its result.
func (r *fixRig) apply(id string, fact intake.Fact) intake.Result {
	r.t.Helper()
	return applyFacts(r.t, r.pool, r.engine)(id, fact)
}

// fixMoveBack is the implementer's move of LEGION-208 back to to while it runs fix 1.
func fixMoveBack(to phase.Phase) intake.BackwardMove {
	return intake.BackwardMove{Issue: "LEGION-208", Requester: claim.RoleImplementer, To: to, Reason: "the check fails for the plan's design", Fix: 1}
}

// fixCompletion is the implementer's completion of fix 1 of LEGION-208's task, reporting commit.
func fixCompletion(commit string) intake.HandoffComplete {
	token, _ := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	return intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: token,
		Summary: "the fix is pushed", Commit: commit, HandoffRecord: fixRecord, HandoffVersion: 2, Fix: 1}
}

// assertToldOwnerOnce fails unless LEGION-208's owner holds one ci-failed notice, naming check
// and fixHead.
func (r *fixRig) assertToldOwnerOnce(check string) {
	r.t.Helper()
	told := r.ciFailed()
	if len(told) != 1 || told[0].Role != claim.RoleArchitect {
		r.t.Fatalf("the ci-failed notices = %+v, want one to the owner", told)
	}
	assertNames(r.t, "the ci-failed notice", told[0].Reason, []string{check, fixHead})
}

// assertStoppedAtItsCheck fails unless LEGION-208's task stopped at its end for check failing at
// fixHead, as a task with no step to return to stops (assertStoppedFrom, from its retro, the
// notice the implementer's, whose retro the stop holds), and no retro started.
func (r *fixRig) assertStoppedAtItsCheck(check string) {
	r.t.Helper()
	r.assertStoppedFrom(phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleImplementer, check, fixHead)
	if starts := startsIn(r.t, r.pool, "LEGION-208", claim.RoleImplementer, phase.Retro); len(starts) != 0 {
		r.t.Fatalf("the retro's starts = %+v under the stop, want none", starts)
	}
}

// assertStoppedFrom fails unless LEGION-208's task stopped at place as a task with no step to
// return to stops (stopUnreturned): the issue held from from for the stopped task, the task stopped
// at place for a reason that names each of names, and the owner told once, by the stop's one
// task-stopped notice of role in from, which names the stop and each of names, and by no ci-failed
// notice.
func (r *fixRig) assertStoppedFrom(from phase.Phase, place record.TaskPlace, role claim.Role, names ...string) {
	r.t.Helper()
	issue := issueOf(r.t, r.pool, r.engine, "LEGION-208")
	if issue.Phase != phase.Held || !holdIs(issue.Hold, from, record.HoldTaskStopped, r.holdSince()) {
		r.t.Fatalf("LEGION-208 stands in %s with hold %+v, want held from %s for the stopped task", issue.Phase, issue.Hold, from)
	}
	task := taskOf(r.t, r.pool, r.engine, "LEGION-208")
	if task.State != record.TaskStopped || task.Place != place {
		r.t.Fatalf("task a is %s at %+v, want stopped at %+v", task.State, task.Place, place)
	}
	assertNames(r.t, "the stopped task's reason", task.StoppedReason, names)
	if told := r.ciFailed(); len(told) != 0 {
		r.t.Fatalf("the ci-failed notices = %+v, want none: the stop's notice is the one", told)
	}
	stopped := noticesOf(r.t, r.pool, "LEGION-208", "task-stopped")
	if len(stopped) != 1 || stopped[0].Role != role || stopped[0].Phase != from {
		r.t.Fatalf("the task-stopped notices = %+v, want one of the %s in %s", stopped, role, from)
	}
	assertNames(r.t, "the task-stopped notice", stopped[0].Reason, append([]string{"task a of LEGION-208 was stopped"}, names...))
}

// assertNames fails unless text names each of named and none of unnamed, what naming the text.
func assertNames(t *testing.T, what, text string, named []string, unnamed ...string) {
	t.Helper()
	for _, fact := range named {
		if !strings.Contains(text, fact) {
			t.Fatalf("%s = %q, want it to name %q", what, text, fact)
		}
	}
	for _, fact := range unnamed {
		if strings.Contains(text, fact) {
			t.Fatalf("%s = %q, want it not to name %q", what, text, fact)
		}
	}
}

// ciFailed is each ci-failed notice of LEGION-208, oldest first.
func (r *fixRig) ciFailed() []record.Notice {
	r.t.Helper()
	return noticesOf(r.t, r.pool, "LEGION-208", "ci-failed")
}

// assertRetroStarted fails unless LEGION-208 stands in its retro with no hold and one start of
// its retro, and answers that start.
func (r *fixRig) assertRetroStarted() record.SuperviseRequest {
	r.t.Helper()
	if issue := issueOf(r.t, r.pool, r.engine, "LEGION-208"); issue.Phase != phase.Retro || issue.Hold != nil {
		r.t.Fatalf("LEGION-208 stands in %s with hold %+v, want its retro", issue.Phase, issue.Hold)
	}
	starts := startsIn(r.t, r.pool, "LEGION-208", claim.RoleImplementer, phase.Retro)
	if len(starts) != 1 {
		r.t.Fatalf("the retro's starts = %+v, want one", starts)
	}
	return starts[0]
}

// assertTaskAtItsRetro fails unless task a of LEGION-208 stands at its retro, held there for the
// hold its issue stands under (record.TaskHeld, PlanTask.HoldReason): a hold before the retro holds
// the task with its issue, as each task of a plan holds on its own.
func (r *fixRig) assertTaskAtItsRetro() {
	r.t.Helper()
	issue := issueOf(r.t, r.pool, r.engine, "LEGION-208")
	task := taskOf(r.t, r.pool, r.engine, "LEGION-208")
	if issue.Hold == nil || task.State != record.TaskHeld || task.HoldReason != issue.Hold.Reason || task.Place != (record.TaskPlace{Kind: record.PlaceRetro}) {
		r.t.Fatalf("task a is %s (hold reason %q) at %+v, want held at its retro for its issue's hold %+v", task.State, task.HoldReason, task.Place, issue.Hold)
	}
}

// assertEndHold fails unless LEGION-208 stands held before its retro for reason, from retro, and
// no retro started.
func (r *fixRig) assertEndHold(reason record.HoldReason) record.Issue {
	r.t.Helper()
	issue := issueOf(r.t, r.pool, r.engine, "LEGION-208")
	if issue.Phase != phase.Held || !holdIs(issue.Hold, phase.Retro, reason, r.holdSince()) {
		r.t.Fatalf("LEGION-208 stands in %s with hold %+v, want held from retro for %s since %s", issue.Phase, issue.Hold, reason, r.holdSince())
	}
	if starts := startsIn(r.t, r.pool, "LEGION-208", claim.RoleImplementer, phase.Retro); len(starts) != 0 {
		r.t.Fatalf("the retro's starts = %+v under the hold, want none", starts)
	}
	return issue
}

// holdIs says whether hold holds an issue from from for reason, begun at since: the moment the
// move into held stamped (record.Hold.Since), at any moment where since is the zero time.
func holdIs(hold *record.Hold, from phase.Phase, reason record.HoldReason, since time.Time) bool {
	return hold != nil && hold.From == from && hold.Reason == reason && hold.Since != nil && (since.IsZero() || hold.Since.Equal(since))
}

// holdSince is the moment a move into held stamps on LEGION-208 (record.Hold.Since): the engine's
// clock, where it reads one instant, and the zero time where the test gave the engine a clock that
// moves at each read (movingClocks), which reads no one instant.
func (r *fixRig) holdSince() time.Time {
	if _, moves := movingClocks.Load(r.engine); moves {
		return time.Time{}
	}
	return r.engine.now()
}

// releaseBefore writes LEGION-208's task as not marked, as the migration that adds the mark leaves
// every task it finds: it takes no fix.
func (r *fixRig) releaseBefore() {
	r.t.Helper()
	tag, err := r.pool.Exec(r.t.Context(), `update plan_tasks set fixes_ci = false where issue = 'LEGION-208'`)
	if err != nil {
		r.t.Fatalf("write the task as the upgrade found it: %v", err)
	}
	if tag.RowsAffected() == 0 {
		r.t.Fatalf("write the task as the upgrade found it: changed 0 rows")
	}
}

// moveFact moves LEGION-208 on trigger as a fact of the table's moves it: the move, then the fix
// rule at the tail of the fact (applyAndFix), in one transaction.
func (r *fixRig) moveFact(trigger TriggerKind, target phase.Phase, handoff record.PhaseRow) {
	r.t.Helper()
	onStored(r.t, r.pool, r.engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := firstScope(ctx, tx, r.engine, issue)
		if err != nil {
			return err
		}
		pr, err := r.engine.scopePullRequest(ctx, tx, s)
		if err != nil {
			return err
		}
		place := record.TaskPlace{}
		if target != "" {
			place, _ = s.walk.PlaceOf(target)
		}
		if err := r.engine.transition(ctx, tx, s, trigger, place, handoff, pr, moveWhy{Reason: "the step test's move"}); err != nil {
			return err
		}
		return r.engine.fixRule(ctx, tx, issue.Key)
	})
}

// approves is the review's approval of LEGION-208, its report written on the reviewer's row.
func (r *fixRig) approves() {
	r.t.Helper()
	r.move(TriggerReviewApproved, "", r.reviewerReported())
}

// ciRunsAtTheEnd gives LEGION-208's head the states of a task whose one CI check still runs:
// k-unit, which no CI job runs, read fail by its tester, k-ci2 passed and k-ci running.
func (r *fixRig) ciRunsAtTheEnd() {
	r.t.Helper()
	r.at(fixHead, noCIJob("k-unit"), ciPassing("k-ci2"), jobRunning("k-ci"))
}

// at applies each of states as one check.state_changed event of LEGION-208 at head, beside
// fixChecks as the head's set.
func (r *fixRig) at(head string, states ...intake.DispatchCheckState) {
	r.t.Helper()
	for _, state := range states {
		r.serial++
		applyStates(r.t, r.pool, r.engine, "LEGION-208", statesRepo, head, r.serial, ofSet(state, fixChecks...))
	}
}

// noCIJob is check's state at a head where no CI job runs it: its tester's fail, with no ci_case.
func noCIJob(check string) intake.DispatchCheckState {
	return stateOf(check, "no", "fail", "tester")
}

// ciPassing is check's state at a head where its CI job passed.
func ciPassing(check string) intake.DispatchCheckState {
	return inCI(stateOf(check, stateYes, "", "ci"), "success")
}

// jobRunning is check's state at a head while its CI job has not ended there.
func jobRunning(check string) intake.DispatchCheckState {
	return inCI(stateOf(check, "no", reasonNoResult, "ci"), record.CINotCompleted)
}

// assertWay fails unless the latest fix of LEGION-208's task took way, the issue stands in at, the
// latest start of role there moves its working copy to moveTo, the task counts pass returns, pair
// among them where pair is not "", and the commit the next review names is still the one the
// reviewer's own review read, X (fixAfterReview): the way after a fix moves the branch's head, never
// the commit the reviewer last read, so the next review reads from X to the new head.
func (r *fixRig) assertWay(way fixWay, at phase.Phase, role claim.Role, moveTo string, pass int, pair string) {
	r.t.Helper()
	if fix := r.latestFix(); fixWay(fix.Way) != way {
		r.t.Fatalf("the fix took way %d, want %d: %+v", fix.Way, way, fix)
	}
	assertPhase(r.t, r.pool, at)
	starts := r.startsOf(role)
	if len(starts) == 0 || starts[len(starts)-1].Phase != at || starts[len(starts)-1].MoveTo != moveTo {
		r.t.Fatalf("the %s's starts = %+v, want the latest in %s moving its working copy to %q", role, starts, at, moveTo)
	}
	counts := r.counts()
	if counts.Pass != pass || (pair != "" && counts.BackwardMoves[pair] != 1) {
		r.t.Fatalf("the task counts %+v, want %d returns, %q among them", counts, pass, pair)
	}
	if reviewed := roleRowOf(r.t, r.pool, r.engine, "LEGION-208", claim.RoleReviewer).ReviewedHead; reviewed != fixHead {
		r.t.Fatalf("the commit the next review names is %q, want %s, the one the reviewer's review read", reviewed, fixHead)
	}
}

// assertWayDropped fails unless the latest fix of LEGION-208's task a has ended with result at
// endHead and takes no way (wayNone).
func (r *fixRig) assertWayDropped(result, endHead string) {
	r.t.Helper()
	if fix := r.latestFix(); fix.State != record.FixEnded || fix.Result != result || fix.EndHead != endHead || fixWay(fix.Way) != wayNone {
		r.t.Fatalf("the fix = %+v, want it ended %s at %s, taking no way", fix, result, endHead)
	}
}

// stepStops is the role of each step_stop the outbox holds for LEGION-208, oldest first.
func (r *fixRig) stepStops() []string {
	r.t.Helper()
	var roles []string
	for _, stop := range superviseRowsOf(r.t, r.pool, "LEGION-208", "step_stop") {
		roles = append(roles, string(stop.Role))
	}
	return roles
}

// stop is the owner's stop of LEGION-208's task a.
func (r *fixRig) stop() {
	r.t.Helper()
	if result := r.apply("stop", ownersStop(r.t, issueOf(r.t, r.pool, r.engine, "LEGION-208"), "a")); result.Refusal != nil {
		r.t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}
}

// besideFix1 is role's branch beside fix 1 of LEGION-208's task a at generation 1.
func besideFix1(t *testing.T, role claim.Role) string {
	t.Helper()
	branch, err := claim.BesideBranch("LEGION-208", 1, "a", 1, role)
	if err != nil {
		t.Fatalf("name the %s's branch beside fix 1: %v", role, err)
	}
	return branch
}

// stepReader is the reader line of role's own step in p, at the entry the run of its step holds now
// (roleEntryOf: a phase worker's entry is its run's).
func (r *fixRig) stepReader(role claim.Role, p phase.Phase) string {
	r.t.Helper()
	return fmt.Sprintf("%s@%d", p, roleEntryOf(r.t, r.pool, r.engine, "LEGION-208", role).Entry.Entry)
}

// receivers is the role of each CI news row of purpose the outbox holds for LEGION-208, sorted.
func (r *fixRig) receivers(purpose record.CINewsPurpose) []string {
	r.t.Helper()
	var roles []string
	for _, n := range r.newsOf() {
		if n.Purpose == purpose {
			roles = append(roles, string(roleOf(r.t, n.Role)))
		}
	}
	slices.Sort(roles)
	return roles
}

// assignments is the line of each repair assignment of LEGION-208, oldest first:
// `<role> <reader> <check>@<head> <ciCase> fix <fix>`.
func (r *fixRig) assignments() []string {
	r.t.Helper()
	var lines []string
	for _, n := range r.newsOf() {
		if n.Purpose != record.CINewsAssignment || n.Assigned == nil {
			continue
		}
		a := n.Assigned
		lines = append(lines, fmt.Sprintf("%s %s %s@%s %s fix %d", roleOf(r.t, n.Role), readerLine(n.Reader), a.Check, a.Head, a.CICase, a.Fix))
	}
	return lines
}

// newsOf is each CI news row the outbox holds for LEGION-208, oldest first.
func (r *fixRig) newsOf() []record.CINews {
	r.t.Helper()
	var news []record.CINews
	for _, row := range issueOutboxOf(r.t, r.pool, "LEGION-208", string(record.OutboxKindCINews)) {
		var n record.CINews
		if err := json.Unmarshal(row.payload, &n); err != nil {
			r.t.Fatalf("decode the CI news row %s: %v", row.payload, err)
		}
		news = append(news, n)
	}
	return news
}

// readerLine is the work reader names: `<phase>@<entry>` of a step, `fix-<n>@<entry>` of a fix,
// and "" where the row names no reader.
func readerLine(reader *record.CIReader) string {
	switch {
	case reader == nil:
		return ""
	case reader.Fix > 0:
		return fmt.Sprintf("fix-%d@%d", reader.Fix, reader.Entry)
	default:
		return fmt.Sprintf("%s@%d", reader.Phase, reader.Entry)
	}
}

// roleOf is the role of LEGION-208 whose claim token is token, failing t for any other token.
func roleOf(t *testing.T, token string) claim.Role {
	t.Helper()
	for _, role := range newsRoles {
		if roleToken(t, role) == token {
			return role
		}
	}
	t.Fatalf("the token %q is no role of LEGION-208", token)
	return ""
}

// latestFix is fix of LEGION-208's task a as the store holds it now.
func (r *fixRig) latestFix() record.TaskFix {
	r.t.Helper()
	var fix *record.TaskFix
	applyInTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		fix, err = r.engine.store.LatestFix(ctx, tx, "LEGION-208", 1, "a")
		return err
	})
	if fix == nil {
		r.t.Fatal("LEGION-208's task a holds no fix")
	}
	return *fix
}

// fixStarts is each start of a fix the outbox holds for LEGION-208, oldest first.
func (r *fixRig) fixStarts() []record.SuperviseRequest {
	r.t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range superviseRowsOf(r.t, r.pool, "LEGION-208", "start") {
		if start.Fix > 0 {
			starts = append(starts, start)
		}
	}
	return starts
}

// readJob applies the answer of the read of fix 1's job of task a of LEGION-208.
func (r *fixRig) readJob(read intake.FixJobRead) {
	r.t.Helper()
	read.Key, read.Generation, read.Task, read.Fix = "LEGION-208", 1, "a", 1
	applyRefusingNothing(r.t, r.pool, r.engine, read)
}

// startedFix is LEGION-208 in reviewing on `implementer tester reviewer`, k-ci failed at fixHead,
// and the read of fix 1's job answered read (its key, run, task and fix filled in here).
func startedFix(t *testing.T, read intake.FixJobRead) *fixRig {
	t.Helper()
	r := reviewing(t)
	r.fails(fixHead, "k-ci")
	r.readJob(read)
	return r
}

// fixPage is the address of the page of the CI job a fix's read finds.
const fixPage = "https://ci.example/run/7"

// fixPushes applies the fix's push of head onto the branch of LEGION-208's task from fixHead, the
// head its check failed at: the push GitHub delivers, then the synchronize that moves the pull
// request's head.
func (r *fixRig) fixPushes(head string) {
	r.t.Helper()
	r.apply("fix-push", intake.Push{Repo: statesRepo, Branch: "legion/LEGION-208", Before: fixHead, After: head, Pusher: "legion-implementer[bot]"})
	r.apply("fix-sync", intake.PullRequestSynchronized{Repo: statesRepo, Number: 42, Branch: "legion/LEGION-208", Before: fixHead, HeadSHA: head})
}

// reviewOf applies review id of LEGION-208's pull request in state, as the reviewer's own session
// submits it through the review App: its Legion footer names that session, head as the head it
// read, and the entry the reviewer's row stands at (roundReviewBody). It is submitted an hour after
// the engine's clock, so after any completion of the reviewer's: the reviewer's answer to a round
// its completion left undecided (reviewersAnswer).
func (r *fixRig) reviewOf(id int64, state, head string) {
	r.t.Helper()
	r.apply(fmt.Sprintf("review-%d", id), intake.PullRequestReview{Repo: statesRepo, Number: 42, ID: id, State: state, CommitID: head,
		Author: testReviewApp, Body: roundReviewBody(r.t, r.pool, "ses-reviewer", "reviewed", head), SubmittedAt: stepClock.Add(time.Hour)})
}

// startFactsIn is the typed facts a start of the step of LEGION-208's task standing in at would be
// told now (startFacts).
func (r *fixRig) startFactsIn(at phase.Phase) startFacts {
	r.t.Helper()
	var facts startFacts
	onStored(r.t, r.pool, r.engine, "LEGION-208", func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		s, err := firstScope(ctx, tx, r.engine, issue)
		if err != nil {
			return err
		}
		w := s.walk
		w.Place, _ = w.PlaceOf(at)
		issue.Phase, issue.Hold = at, nil
		facts, err = r.engine.startFacts(ctx, tx, issue, w)
		return err
	})
	return facts
}

// fixRecord is the handoff record the implementer's completion of a fix names.
const fixRecord = "fix-implement-record"

// reviewerReported writes the reviewer's report on its phases row, as its completion writes it,
// naming reviewedCommit, and answers the row: the report the step after the review is told.
func (r *fixRig) reviewerReported() record.PhaseRow {
	r.t.Helper()
	row := roleRowOf(r.t, r.pool, r.engine, "LEGION-208", claim.RoleReviewer)
	row.Issue, row.Role = "LEGION-208", claim.RoleReviewer
	row.HandoffRecord, row.HandoffVersion, row.HandoffCommit, row.Summary = reviewRecord, 1, reviewedCommit, "approved"
	applyInTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error { return r.engine.store.PutPhase(ctx, tx, row) })
	return row
}

// newsRoles are the roles a CI news row of LEGION-208 is published to.
var newsRoles = []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger}

// reviewedCommit is the commit the reviewer's report names: the task that is told the report names
// it, and no other part of a retro's task does.
const reviewedCommit = headThree

var (
	reviewingTesting      = phase.Pair(phase.Reviewing, phase.Testing)
	reviewingImplementing = phase.Pair(phase.Reviewing, phase.Implementing)
	retroTesting          = phase.Pair(phase.Retro, phase.Testing)
)
