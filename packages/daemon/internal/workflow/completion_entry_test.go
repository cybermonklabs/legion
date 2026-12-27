package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stepHead is the commit every completion of these tests reports.
const stepHead = "0123456789abcdef0123456789abcdef01234567"

// stepRootHead is the head stepRoot's pull request #42 stands at, the one commit at which an
// implementation step's pass moves the task on while the record holds that pull request.
const stepRootHead = "head"

// stepReports applies role's completion of key at its generation 1 with summary, naming the
// handoff record handoffRecord ("" for none), at stepHead, as the route hands it to the engine,
// and fails the test on a refusal.
func stepReports(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, summary, handoffRecord string) {
	t.Helper()
	stepReportsAt(t, pool, engine, key, role, summary, handoffRecord, stepHead)
}

// stepReportsAt is stepReports at commit.
func stepReportsAt(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, summary, handoffRecord, commit string) {
	t.Helper()
	token := wakeTokenOf(t, key, role)
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: token, Summary: summary, Commit: commit,
		HandoffRecord: handoffRecord, HandoffVersion: 1}
	if result := complete(t, pool, engine, string(role)+"-"+handoffRecord+"-"+summary, fact); result.Refusal != nil {
		t.Fatalf("the %s's completion of %s was refused: %+v", role, key, result.Refusal)
	}
}

// stepPlace is the step at place n of a task.
func stepPlace(n int) record.TaskPlace { return record.TaskPlace{Kind: record.PlaceStep, Position: n} }

// A completion of a phase its role has left is recorded on the role's row, and moves nothing,
// where the daemon started the role and the role's run has reported nothing (the workflow core's leftItsPhase): on the
// default plan, today's line, which an issue that ran with no plan rows takes at the upgrade
// (seedAt), the tester's findings after the daemon moved the issue on without it.
// The route read its entry before the fact's lock, and the fact carries it; the workflow core
// judges it on the runs the fact's transaction reads, by rule 8 of its report. Here, on today's
// line, the tester's turn took the task of entry `first`; a
// move back the tester did not make sent the work back, the implementer's completion handed
// testing to the tester again on entry `second`, and a second such move sent the work back before
// that run reported. The tester's completion of entry `first` is refused
// HANDOFF_NOT_CURRENT_PHASE, unspent, and the row keeps what it held: the route answers the same
// for a role that does not work the issue's phase, behind its entry. The controls, the completion
// of entry `second` and one of no entry, are recorded on the row.
func TestACompletionOfALeftPhaseOfAnEntryRaisedSinceIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		entry    func(first, second int64) int64
		recorded bool
	}{
		{"the tester's completion of the entry the first move back left", func(first, _ int64) int64 { return first }, false},
		{"the control: the tester's completion of the entry it stands on", func(_, second int64) int64 { return second }, true},
		{"the control: a completion of no entry", func(int64, int64) int64 { return 0 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			root := stepRoot(t, pool, phase.Implementing)
			seedAt(t, pool, root, phase.Implementing)
			tester := seedPhaseWorker(t, pool, root.Key, claim.RoleTester, "")
			stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1", stepRootHead)
			assertPhase(t, pool, phase.Testing)
			first := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry

			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})
			assertPhase(t, pool, phase.Implementing)
			stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2", stepRootHead)
			assertPhase(t, pool, phase.Testing)
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})
			assertPhase(t, pool, phase.Implementing)
			second, secondEntry := roleRowOf(t, pool, engine, root.Key, claim.RoleTester), roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry
			if secondEntry <= first || second.Completed() {
				t.Fatalf("the tester's row = %+v on entry %d after the second entry, want an unreported run above entry %d", second, secondEntry, first)
			}

			entry := tc.entry(first, secondEntry)
			result := complete(t, pool, engine, "tester-late", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester,
				Claim: tester, Summary: "tested", Commit: stepHead, Verdict: "pass", Entry: entry, HandoffRecord: "test-late", HandoffVersion: 1})
			after := roleRowOf(t, pool, engine, root.Key, claim.RoleTester)
			assertPhase(t, pool, phase.Implementing)
			if tc.recorded {
				if result.Refusal != nil || after.HandoffRecord != "test-late" {
					t.Fatalf("the tester's completion of entry %d, its entry %d: refusal %+v, row %+v; want it recorded on the row",
						entry, secondEntry, result.Refusal, after)
				}
				return
			}
			if refusalCode(result) != "HANDOFF_NOT_CURRENT_PHASE" || !result.Unspent {
				t.Fatalf("the tester's completion of entry %d, its entry %d: refusal %+v, unspent %t; want HANDOFF_NOT_CURRENT_PHASE, unspent",
					entry, secondEntry, result.Refusal, result.Unspent)
			}
			if after.HandoffRecord != second.HandoffRecord || after.Verdict != second.Verdict || !after.CompletedAt.Equal(second.CompletedAt) {
				t.Fatalf("the refused completion wrote the tester's row: %+v, want it as it stood: %+v", after, second)
			}
		})
	}
}

// The completion route reads the entry a completion is of before the fact's lock (api's
// answerCompletion), and the fact carries it; the workflow core judges it on the runs the fact's
// transaction reads, by rule 8 of its report, so a completion of an entry raised in between moves
// nothing. Here, on the plan `implementer tester
// reviewer`, the route read the tester's entry `first` and passed the completion; then, while that
// turn still ran, the tester's step was entered again on entry `second`, in one of two ways.
// Forward: a move back the tester did not make sent the work back to implementing, and the
// implementer's completion entered testing again. Back: the issue moved on to reviewing, and the
// reviewer's move back to testing entered it again, which marks the entry as raised by a move back
// (record.RunEntry.MovedBack). The completion carries entry `first`, as the route builds it.
//
// The tester's testing ends with a record: its behind completion is refused at a commit the pull
// request has left. At the head the pull request is at, it is taken after the forward entry, as
// the route takes it, and refused after the move back, which asks for testing's work to be done
// again at the head already there. Each refusal is unspent and writes nothing on the row. The
// controls are the completions of the entry that stands, which move the issue on to reviewing.
func TestACompletionOfAnEntryRaisedAfterTheRoutesReadMovesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// back is whether the reviewer's move back enters testing again, rather than the
		// implementer's completion after a move back to implementing.
		back   bool
		stale  bool
		commit string
		// refused is the refusal's code, "" for a completion that is taken.
		refused string
		// then is the phase the issue stands in after the completion.
		then phase.Phase
	}{
		{"the tester's pass of the entry the forward entry left, at a commit the pull request left", false, true, stepHead, "HANDOFF_STALE_ENTRY", phase.Testing},
		{"the tester's pass of the entry the forward entry left, at the pull request's head", false, true, "head", "", phase.Reviewing},
		{"the control: the tester's pass of the entry the forward entry raised", false, false, stepHead, "", phase.Reviewing},
		{"the tester's pass of the entry the reviewer's move back left, at the pull request's head", true, true, "head", "HANDOFF_STALE_ENTRY", phase.Testing},
		{"the control: the tester's pass of the entry the reviewer's move back raised, at the pull request's head", true, false, "head", "", phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1", stepRootHead)
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			first := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry

			// While the tester's turn of entry `first` still runs, step 2 is entered again.
			if tc.back {
				move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
				assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(3))
				move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})
			} else {
				move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
				assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
				stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2", stepRootHead)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			second, secondRun := roleRowOf(t, pool, engine, root.Key, claim.RoleTester), roleEntryOf(t, pool, engine, root.Key, claim.RoleTester)
			if secondRun.Entry.Entry <= first || secondRun.Entry.MovedBack != tc.back {
				t.Fatalf("the tester stands on entry %d, raised by a move back %t, after the re-entry; want one above %d, raised by a move back %t",
					secondRun.Entry.Entry, secondRun.Entry.MovedBack, first, tc.back)
			}

			entry := secondRun.Entry.Entry
			if tc.stale {
				entry = first
			}
			result := complete(t, pool, engine, "tester-pass", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester,
				Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleTester)), Summary: "checked", Commit: tc.commit, Verdict: "pass", Entry: entry,
				HandoffRecord: "test-2", HandoffVersion: 1})
			got := issueOf(t, pool, engine, root.Key)
			if refusalCode(result) != tc.refused || got.Phase != tc.then {
				t.Fatalf("the tester's pass of entry %d at %s, with entry %d standing at step 2: refusal %+v, %s now stands in %s; want refusal %q and %s",
					entry, tc.commit, secondRun.Entry.Entry, result.Refusal, root.Key, got.Phase, tc.refused, tc.then)
			}
			if tc.refused == "" {
				return
			}
			if !result.Unspent {
				t.Fatalf("the refused completion of entry %d left its fact spent, want it unspent, as the route's refusal of the same rule records nothing under the completion's key", entry)
			}
			if after, afterRun := roleRowOf(t, pool, engine, root.Key, claim.RoleTester), roleEntryOf(t, pool, engine, root.Key, claim.RoleTester); after.Verdict != second.Verdict ||
				!after.CompletedAt.Equal(second.CompletedAt) || after.HandoffRecord != second.HandoffRecord ||
				afterRun.Entry.Entry != secondRun.Entry.Entry {
				t.Fatalf("the refused completion wrote the tester's row: %+v on entry %d, want it as it stood: %+v on entry %d", after, afterRun.Entry.Entry, second, secondRun.Entry.Entry)
			}
		})
	}
}

// The workflow's own stale-entry refusal queues the task of the entry the phase is on to the claim
// in the fact's transaction, as the route's does: here the tester's step was entered again on
// entry `second` and that entry's start is gone from the outbox, as one the outbox fenced out is,
// so the tester's claim is owed it (OwedEntry). The refusal of its completion of entry `first`
// leaves a start of entry `second` queued for it, with that entry's task.
func TestTheWorkflowsStaleEntryRefusalQueuesTheTaskOfTheEntryThePhaseIsOn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1", stepRootHead)
	first := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry
	move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
	stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2", stepRootHead)
	assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
	second := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester)
	if _, err := pool.Exec(t.Context(), `delete from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = 'tester'`, root.Key); err != nil {
		t.Fatalf("take the tester's starts out of the outbox: %v", err)
	}

	result := complete(t, pool, engine, "tester-stale", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester,
		Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleTester)), Summary: "checked", Commit: stepHead, Verdict: "pass", Entry: first,
		HandoffRecord: "test-1", HandoffVersion: 1})
	if refusalCode(result) != "HANDOFF_STALE_ENTRY" || !result.Unspent {
		t.Fatalf("the tester's completion of entry %d with entry %d standing: refusal %+v, unspent %t; want HANDOFF_STALE_ENTRY, unspent",
			first, second.Entry.Entry, result.Refusal, result.Unspent)
	}
	starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
	if len(starts) != 1 || starts[0].Entry != second.Entry.Entry || starts[0].Task != second.Entry.Task {
		t.Fatalf("the tester's queued starts are %+v, want one start of entry %d with its task %q", starts, second.Entry.Entry, second.Entry.Task)
	}
}

// The checker, a role of the issue's plan, runs as step, which ends with no handoff record: its
// completion of an entry raised after the route's read is refused HANDOFF_STALE_ENTRY whatever
// commit it names, records nothing on the row, and leaves the fact unspent; the issue stays at
// step 2. The control completes the entry that stands, starting merging with the retro beside it.
func TestADeploymentStepCompletionOfAnEntryRaisedAfterTheRoutesReadMovesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stale   bool
		refused string
		then    phase.Phase
	}{
		{"the checker's pass of the entry the move back left", true, "HANDOFF_STALE_ENTRY", phase.Step},
		{"the control: the checker's pass of the entry that stands", false, "", phase.Merging},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker")
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = 2", root.Key); err != nil {
				t.Fatalf("store the type of checker: %v", err)
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1", stepRootHead)
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
			first := roleEntryOf(t, pool, engine, root.Key, "checker").Entry.Entry

			// A move back the checker did not make, while its turn of entry `first` still runs;
			// then the implementer's fix enters step 2 again.
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
			stepReportsAt(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2", stepRootHead)
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
			second := roleEntryOf(t, pool, engine, root.Key, "checker")
			secondRow := roleRowOf(t, pool, engine, root.Key, "checker")
			if second.Entry.Entry <= first {
				t.Fatalf("the checker stands on entry %d after the re-entry, want one above %d", second.Entry.Entry, first)
			}

			entry := second.Entry.Entry
			if tc.stale {
				entry = first
			}
			result := complete(t, pool, engine, "checker-pass", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: "checker",
				Claim: wakeTokenOf(t, root.Key, "checker"), Summary: "checked", Commit: stepHead, Verdict: "pass", Entry: entry})
			got := issueOf(t, pool, engine, root.Key)
			if refusalCode(result) != tc.refused || got.Phase != tc.then {
				t.Fatalf("the checker's pass of entry %d at %s, with entry %d standing at step 2: refusal %+v, %s now stands in %s; want refusal %q and %s",
					entry, stepHead, second.Entry.Entry, result.Refusal, root.Key, got.Phase, tc.refused, tc.then)
			}
			if tc.refused == "" {
				return
			}
			if !result.Unspent {
				t.Fatalf("the refused completion of entry %d left its fact spent, want it unspent, as the route's refusal of the same rule records nothing under the completion's key", entry)
			}
			if after := roleRowOf(t, pool, engine, root.Key, "checker"); after.Verdict != secondRow.Verdict || !after.CompletedAt.Equal(secondRow.CompletedAt) ||
				after.HandoffRecord != secondRow.HandoffRecord {
				t.Fatalf("the refused completion wrote the checker's row: %+v, want it as it stood: %+v", after, secondRow)
			}
			if after := roleEntryOf(t, pool, engine, root.Key, "checker"); after.Entry.Entry != second.Entry.Entry || after.Entry.Task != second.Entry.Task {
				t.Fatalf("the refused completion wrote the checker's entry: %+v, want %+v", after.Entry, second.Entry)
			}
		})
	}
}

// The workflow judges a completion's entry after the generation's and the architect's refusals,
// before any answer that writes, so a completion of an entry raised after the route's read is
// refused by the entry fence, and not answered by any rule after it. Here, on the plan
// `implementer tester`, the route read the tester's entry `first` and passed the completion,
// which names the handoff record test-1; then, while that turn still ran, a move back
// the tester did not make sent the work back, the ready transition of implementing
// (TriggerImplementationReady) entered testing again on entry `second`, and the owner stopped the
// task at step 2. The workflow core keeps no stopped state and reads a task the record holds
// stopped as held (workflowcore's line.go), so the issue stands in held, where the tester works
// no phase, and every one of the three completions is refused HANDOFF_NOT_CURRENT_PHASE. What the
// entry fence decides is whether the completion is spent: the fence refuses the completion of
// entry `first` unspent, before the rule of the phase, and the controls, the completion of entry
// `second` and one of no entry, reach that rule and are spent. None of them writes.
func TestACompletionOfAnEntryRaisedBeforeItsTaskWasHeldIsUnspent(t *testing.T) {
	t.Parallel()
	const held = "the tester does not run phase held of LEGION-208; this completion changed nothing"
	for _, tc := range []struct {
		name  string
		entry func(first, second int64) int64
		late  bool
	}{
		{"the tester's completion of the entry the move back left", func(first, _ int64) int64 { return first }, false},
		{"the control: the tester's completion of the entry the stop ended", func(_, second int64) int64 { return second }, true},
		{"the control: a completion of no entry", func(int64, int64) int64 { return 0 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			tester := seedPhaseWorker(t, pool, "LEGION-208", claim.RoleTester, "")
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			first := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry

			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Testing, stepPlace(2))
			apply := applyFacts(t, pool, engine)
			if result := apply("stop", ownersStop(t, root, "a")); result.Refusal != nil {
				t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
			}
			if held := issueOf(t, pool, engine, root.Key); held.Phase != phase.Held ||
				!reflect.DeepEqual(held.Hold, &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped, Since: new(stepClock)}) {
				t.Fatalf("%s after the stop stands in %s with hold %+v, want held from testing for the stopped task since %s", root.Key, held.Phase, held.Hold, stepClock)
			}
			second := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry
			if second <= first {
				t.Fatalf("the tester stands on entry %d after the re-entry, want one above %d", second, first)
			}

			before := reportedOf(t, pool, engine, root.Key, claim.RoleTester, true)
			report := reportOf(claim.RoleTester, tester, "test-1")
			report.Entry = tc.entry(first, second)
			result := complete(t, pool, engine, "late", report)
			if tc.late {
				assertLateReport(t, pool, engine, claim.RoleTester, result, "HANDOFF_NOT_CURRENT_PHASE", held, "test-1", before)
				if result.Unspent {
					t.Fatalf("the late report of entry %d, the stop's entry %d, was left unspent, want it spent", report.Entry, second)
				}
				return
			}
			assertLateReport(t, pool, engine, claim.RoleTester, result, "HANDOFF_NOT_CURRENT_PHASE", held, "", before)
			if !result.Unspent {
				t.Fatalf("the refused completion of entry %d, the stop's entry %d, was spent, want it unspent", report.Entry, second)
			}
		})
	}
}
