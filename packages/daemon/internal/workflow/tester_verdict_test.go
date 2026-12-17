package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// testerVerdict is the tester's completion of key's testing at headOne whose test record carries
// no check states serial, so its verdict decides its step: Dispatch published no state of that
// head, and the route takes the verdict in its place (api's handoffRecord). returnTo names the
// step a fail returns to, 0 naming none.
func testerVerdict(t *testing.T, key, verdict string, returnTo int) intake.HandoffComplete {
	t.Helper()
	return intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleTester,
		Claim: claim.Token(treeRoleToken(t, key, claim.RoleTester)), Commit: headOne, Verdict: verdict,
		Summary: "tested " + verdict, HandoffRecord: "test-1", HandoffVersion: 1, ReturnTo: returnTo}
}

// A tester whose test record carries no check states serial moves by its verdict, as it did before
// the check states decided the move: Dispatch publishes no state of the head, so nothing else can
// decide. A pass takes the task to its next step, and the architect is told the tester's end. The
// control is the same completion carrying serial 0, which waits for the states at its head.
func TestANilSerialTestersPassMovesByItsVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		serial *int64
		want   phase.Phase
	}{
		{"no serial: the verdict decides", nil, phase.Reviewing},
		{"the control: serial 0, the states decide", new(int64(0)), phase.Testing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			completion := testerVerdict(t, "LEGION-208", "pass", 0)
			completion.Claim, completion.StatesSerial = r.tester, tc.serial
			applyRefusingNothing(t, r.pool, r.engine, completion)

			assertPhase(t, r.pool, tc.want)
			if tc.want != phase.Reviewing {
				return
			}
			if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleReviewer)); starts != 1 {
				t.Fatalf("the tester's pass started the reviewer %d times, want once", starts)
			}
			var ends []record.Notice
			for _, notice := range noticesOf(t, r.pool, "LEGION-208", "phase-finished") {
				if notice.Role == claim.RoleTester {
					ends = append(ends, notice)
				}
			}
			if len(ends) != 1 || ends[0].Phase != phase.Testing || ends[0].Summary != "tested pass" ||
				ends[0].WaitsFor != "" || len(ends[0].Failing) != 0 {
				t.Fatalf("the tester's notices = %+v, want one end of testing with its summary and no wait", ends)
			}
		})
	}
}

// A nil-serial tester's fail returns the task to the step its completion named, and to the walk's
// default, the implementation step before it, where it names none.
func TestANilSerialTestersFailReturnsByItsVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		returnTo int
		want     phase.Phase
		role     claim.Role
	}{
		{"returnTo 1 names the planner", 1, phase.Planning, claim.RolePlanner},
		{"no step named returns to the implementer", 0, phase.Implementing, claim.RoleImplementer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			pr := recordedPR(t, pool, root.Key)
			pr.HeadSHA = headOne
			seedPR(t, pool, pr)

			fail := testerVerdict(t, root.Key, "fail", tc.returnTo)
			fail.Claim = wakeTokenOf(t, root.Key, claim.RoleTester)
			applyRefusingNothing(t, pool, engine, fail)

			if got := issueOf(t, pool, engine, root.Key); got.Phase != tc.want {
				t.Fatalf("%s after the tester's fail stands in %s, want %s", root.Key, got.Phase, tc.want)
			}
			if starts := len(roleStartsOf(t, pool, root.Key, tc.role)); starts == 0 {
				t.Fatalf("the tester's fail started no %s", tc.role)
			}
		})
	}
}

// A nil-serial tester whose test record names no head completes with no commit, and its verdict
// still decides its lone step: a pass takes the task to reviewing and starts the reviewer, and a
// fail returns it to the implementer.
func TestANilSerialTestersVerdictNamingNoHeadMovesTheTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		verdict string
		want    phase.Phase
		starts  claim.Role
	}{
		{"pass", phase.Reviewing, claim.RoleReviewer},
		{"fail", phase.Implementing, claim.RoleImplementer},
	} {
		t.Run(tc.verdict, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			completion := testerVerdict(t, "LEGION-208", tc.verdict, 0)
			completion.Claim, completion.Commit = r.tester, ""
			applyRefusingNothing(t, r.pool, r.engine, completion)

			assertPhase(t, r.pool, tc.want)
			if starts := len(roleStartsOf(t, r.pool, "LEGION-208", tc.starts)); starts != 1 {
				t.Fatalf("the tester's %s with no commit started the %s %d times, want once", tc.verdict, tc.starts, starts)
			}
		})
	}
}

// At a join, a nil-serial tester's part is judged by its verdict: a pass with the reviewer's
// approval moves the join on to the owner's acceptance, and a fail returns the work once.
func TestANilSerialJoinedTesterIsJudgedByItsVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		want    phase.Phase
	}{
		{"a pass and an approval accept", "pass", phase.Accepting},
		{"a fail returns the work", "fail", phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, engine, root := joinRoot(t)
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			completion := testerVerdict(t, root.Key, tc.verdict, 0)
			completion.Claim = claim.Token(treeRoleToken(t, root.Key, claim.RoleTester))
			applyRefusingNothing(t, pool, engine, completion)
			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Testing {
				t.Fatalf("%s after the tester's report alone stands in %s, want testing", root.Key, got.Phase)
			}
			if row := roleRowOf(t, pool, engine, root.Key, claim.RoleTester); row.Verdict != tc.verdict || row.StatesSerial != nil {
				t.Fatalf("the joined tester's row = verdict %q serial %v, want %q and no serial", row.Verdict, row.StatesSerial, tc.verdict)
			}

			reviewerDecides(t, pool, engine, "approved", headOne, "ship it")

			if got := issueOf(t, pool, engine, root.Key); got.Phase != tc.want {
				t.Fatalf("%s after both reports stands in %s, want %s", root.Key, got.Phase, tc.want)
			}
		})
	}
}

// The tester's input attestations of a nil-serial completion are written at the completion, from
// its verdict: a pass passes every input, and a fail fails the inputs it named.
func TestANilSerialTestersAttestationsComeFromItsVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		failed  []string
		a, b    string
	}{
		{"a pass passes every input", "pass", nil, "pass", "pass"},
		{"a fail fails the input it names", "fail", []string{"a"}, "fail", "pass"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testerFixture(t)
			fact := completedBy(t, f.issue.Key, claim.RoleTester, "test-c", "c", tc.verdict)
			fact.Commit, fact.HandoffRecord, fact.FailedTasks = f.heads["c"], "verdict-c", tc.failed
			// completedBy sends a tester with serial 0 and no verdict; this record carries no serial,
			// so its verdict is what decides.
			fact.Verdict, fact.StatesSerial = tc.verdict, nil
			fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleTester).Entry.Entry
			mustTake(t, "C's completion with no serial", applyFactsRaw(t, f.pool, f.engine)("verdict-c", fact))

			if got := testerVerdicts(t, f); got["a"] != tc.a || got["b"] != tc.b {
				t.Fatalf("the tester's attestations are %v, want a %s and b %s", got, tc.a, tc.b)
			}
		})
	}
}

// A joined nil-serial tester writes its input attestations at its completion, from its verdict,
// though its report alone moves no join and settleJoin writes none for it: here task c runs
// tester+reviewer, and the tester's fail naming input a fails a and passes b while the reviewer
// has not reported.
func TestANilSerialJoinedTestersAttestationsComeFromItsVerdict(t *testing.T) {
	t.Parallel()
	f := newAttestationFixture(t,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"impl-a"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"impl-b"}, state: record.TaskPassed, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester", plan.JoinMark + "reviewer"}, agents: []claim.Agent{"test-c", "review-c"}, needs: []string{"a", "b"},
			state: record.TaskRunning, place: stepPlace(1)})
	deliverStart(t, f.pool, f.issue.Key, "c", claim.RoleTester)
	fact := completedBy(t, f.issue.Key, claim.RoleTester, "test-c", "c", "fail")
	fact.Commit, fact.HandoffRecord, fact.FailedTasks = f.heads["c"], "verdict-c", []string{"a"}
	fact.Verdict, fact.StatesSerial = "fail", nil
	fact.Entry = taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleTester).Entry.Entry
	mustTake(t, "C's joined fail with no serial naming a", applyFactsRaw(t, f.pool, f.engine)("verdict-c", fact))

	if got := testerVerdicts(t, f); got["a"] != "fail" || got["b"] != "pass" {
		t.Fatalf("the joined tester's attestations are %v, want a fail and b pass from its verdict", got)
	}
}

// A check state event of the head a nil-serial tester tested moves nothing: that completion was
// decided by its verdict, and no state decides it again. The control is the same event after a
// completion carrying a serial, which the event moves.
func TestAStateEventMovesNothingForANilSerialTester(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		serial *int64
		stands phase.Phase
	}{
		{"no serial: the state moves nothing", nil, phase.Reviewing},
		{"the control: a serial, the state decides", new(int64(0)), phase.Implementing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStatesRig(t, phase.Testing)
			completion := testerVerdict(t, "LEGION-208", "pass", 0)
			completion.Claim, completion.StatesSerial = r.tester, tc.serial
			if tc.serial != nil {
				completion.Verdict = ""
			}
			applyRefusingNothing(t, r.pool, r.engine, completion)
			moved := tc.serial == nil
			if got := issueOf(t, r.pool, r.engine, "LEGION-208").Phase; (got == phase.Reviewing) != moved {
				t.Fatalf("%s after the completion stands in %s, want testing until its states arrive", "LEGION-208", got)
			}

			r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1"))

			assertPhase(t, r.pool, tc.stands)
			if tc.serial != nil {
				return
			}
			var told []record.Notice
			for _, notice := range noticesOf(t, r.pool, "LEGION-208", "phase-finished") {
				if notice.Role == claim.RoleTester {
					told = append(told, notice)
				}
			}
			if len(told) != 1 || told[0].WaitsFor != "" || len(told[0].Failing) != 0 {
				t.Fatalf("the tester's notices = %+v, want the pass's end alone: the state decided nothing", told)
			}
			if starts := len(roleStartsOf(t, r.pool, "LEGION-208", claim.RoleImplementer)); starts != 0 {
				t.Fatalf("the state event of a verdict's head started the implementer %d times, want none", starts)
			}
		})
	}
}

// heldStateOf is the state the record holds of check at head of the issue, for the tests that
// read what a state event left behind.
func heldStateOf(t *testing.T, pool *pgxpool.Pool, head, check string) string {
	t.Helper()
	var held record.HeadStates
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		held, err = record.NewStore().HeadStates(t.Context(), tx, "LEGION-208", statesRepo, head)
		return err
	})
	return held.States[check].State
}

// The state event of a nil-serial tester's head is still held, as every state event is: it decides
// no move, and the record keeps it.
func TestAStateEventOfANilSerialTestersHeadIsStillHeld(t *testing.T) {
	t.Parallel()
	r := newStatesRig(t, phase.Testing)
	completion := testerVerdict(t, "LEGION-208", "pass", 0)
	completion.Claim = r.tester
	applyRefusingNothing(t, r.pool, r.engine, completion)

	r.states(headOne, 1, ofSet(stateOf("k1", "no", "fail"), "k1"))

	if got := heldStateOf(t, r.pool, headOne, "k1"); got != "no" {
		t.Fatalf("the record holds k1 at %s as %q, want no: every state event is held", headOne, got)
	}
	if !strings.Contains(r.logged.String(), "a check state is held") {
		t.Fatal("the engine logged no held state for the event of a verdict's head")
	}
	if got := issueOf(t, r.pool, r.engine, "LEGION-208").Phase; got != phase.Reviewing {
		t.Fatalf("LEGION-208 stands in %s after the held state, want reviewing: the verdict already moved it", got)
	}
}
