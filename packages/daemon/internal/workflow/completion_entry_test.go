package workflow

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// stepHead is the commit every completion of these tests reports.
const stepHead = "0123456789abcdef0123456789abcdef01234567"

// stepReports applies role's completion of key at its generation 1 with summary, naming the
// handoff record handoffRecord ("" for none), as the route hands it to the engine, and fails the
// test on a refusal.
func stepReports(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, summary, handoffRecord string) {
	t.Helper()
	token := wakeTokenOf(t, key, role)
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: token, Summary: summary, Commit: stepHead,
		HandoffRecord: handoffRecord, HandoffVersion: 1}
	if role == claim.RoleTester && handoffRecord != "" {
		fact.StatesSerial = new(int64(0))
	}
	if result := applyFacts(t, pool, engine)(string(role)+"-"+handoffRecord+"-"+summary, fact); result.Refusal != nil {
		t.Fatalf("the %s's completion of %s was refused: %+v", role, key, result.Refusal)
	}
}

// stepPlace is the step at place n of a task.
func stepPlace(n int) record.TaskPlace { return record.TaskPlace{Kind: record.PlaceStep, Position: n} }

// A completion of a phase its role has left is recorded on the role's row, and moves nothing,
// where the daemon started the role and the role's run has reported nothing (leftItsPhase): on the
// default plan, today's line, which an issue that ran with no plan rows takes at the upgrade
// (seedAt), the tester's findings after the daemon moved the issue on without it.
// The route judged its entry on a read before the fact's lock; the workflow judges it again on the
// run of the role's entry its own transaction reads (entryRunOn), with the route's one rule
// (intake.EntryFence). Here, on today's line, the tester's turn took the task of entry `first`; a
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
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			assertPhase(t, pool, phase.Testing)
			first := roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry

			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})
			assertPhase(t, pool, phase.Implementing)
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2")
			assertPhase(t, pool, phase.Testing)
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})
			assertPhase(t, pool, phase.Implementing)
			second, secondEntry := roleRowOf(t, pool, engine, root.Key, claim.RoleTester), roleEntryOf(t, pool, engine, root.Key, claim.RoleTester).Entry.Entry
			if secondEntry <= first || second.Completed() {
				t.Fatalf("the tester's row = %+v on entry %d after the second entry, want an unreported run above entry %d", second, secondEntry, first)
			}

			entry := tc.entry(first, secondEntry)
			result := applyFacts(t, pool, engine)("tester-late", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester,
				Claim: tester, Summary: "tested", Commit: stepHead, Entry: entry, HandoffRecord: "test-late", HandoffVersion: 1, StatesSerial: new(int64(0))})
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

// The completion route judges the entry a completion is of on its own read, before the fact's
// lock (api's answerCompletion); the workflow judges it again on the run of the role's entry its
// own transaction reads (entryRunOn), with the route's one rule (intake.EntryFence), so a
// completion of an entry raised in between moves nothing. Here, on the plan `implementer tester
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
// controls are the completions of the entry that stands, which move the issue on to reviewing
// once Dispatch's check states at the tested head pass.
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
		{"the tester's pass of the entry the forward entry left, at the pull request's head", false, true, headOne, "", phase.Reviewing},
		{"the control: the tester's pass of the entry the forward entry raised", false, false, stepHead, "", phase.Reviewing},
		{"the tester's pass of the entry the reviewer's move back left, at the pull request's head", true, true, headOne, "HANDOFF_STALE_ENTRY", phase.Testing},
		{"the control: the tester's pass of the entry the reviewer's move back raised, at the pull request's head", true, false, headOne, "", phase.Reviewing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			pr := recordedPR(t, pool, root.Key)
			pr.HeadSHA = headOne
			seedPR(t, pool, pr)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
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
				stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2")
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
			testedAs(t, pool, engine, root.Key, tc.commit, true)
			result := applyFacts(t, pool, engine)("tester-pass", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleTester,
				Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleTester)), Summary: "checked", Commit: tc.commit, Entry: entry,
				HandoffRecord: "test-2", HandoffVersion: 1, StatesSerial: new(int64(0))})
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
				!after.CompletedAt.Equal(second.CompletedAt) || after.HandoffRecord != second.HandoffRecord || after.LastHandoff != second.LastHandoff ||
				afterRun.Entry.Entry != secondRun.Entry.Entry {
				t.Fatalf("the refused completion wrote the tester's row: %+v on entry %d, want it as it stood: %+v on entry %d", after, afterRun.Entry.Entry, second, secondRun.Entry.Entry)
			}
		})
	}
}

// The checker, a role of the deployment, runs as step, which ends with no handoff record: its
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
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker")
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = 2", root.Key); err != nil {
				t.Fatalf("store the type of checker: %v", err)
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
			first := roleEntryOf(t, pool, engine, root.Key, "checker").Entry.Entry

			// A move back the checker did not make, while its turn of entry `first` still runs;
			// then the implementer's fix enters step 2 again.
			move(t, pool, engine, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
			assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "rebased", "impl-2")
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
			result := applyFacts(t, pool, engine)("checker-pass", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: "checker",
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
				after.HandoffRecord != secondRow.HandoffRecord || after.LastHandoff != secondRow.LastHandoff {
				t.Fatalf("the refused completion wrote the checker's row: %+v, want it as it stood: %+v", after, secondRow)
			}
			if after := roleEntryOf(t, pool, engine, root.Key, "checker"); after.Entry.Entry != second.Entry.Entry || after.Entry.Task != second.Entry.Task {
				t.Fatalf("the refused completion wrote the checker's entry: %+v, want %+v", after.Entry, second.Entry)
			}
		})
	}
}

// A fix can raise the implementer's entry after the completion route read it, while the task's
// testing or reviewing step runs. The transaction's entry fence reads the current running fix
// even when the route named no fix, or named a fix that ended before the next one started. It
// refuses the old entry HANDOFF_STALE_ENTRY at implementing, naming the current fix, check and
// head, even at the pull request's head: that verdict does not answer the fix's new work. Each
// refusal leaves the fact unmarked and the issue, task, implementer's row and fix unchanged. The
// current-entry control ends the fix with its own report, not the step running beside it.
func TestAFixRaisedAfterTheRoutesReadFencesTheCompletion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		at         phase.Phase
		earlierFix bool
	}{
		{"an ordinary completion while testing", phase.Testing, false},
		{"an ordinary completion while reviewing", phase.Reviewing, false},
		{"fix 1's completion while fix 2 runs", phase.Reviewing, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, head := range []struct {
				name   string
				commit string
			}{
				{"at the pull request's head", fixHead},
				{"at a head the pull request left", leftHead},
			} {
				t.Run(head.name, func(t *testing.T) {
					r := newFixRig(t, returnEngine(), []string{"implementer", "tester", "reviewer"}, TriggerImplementationReady)
					if tc.at == phase.Reviewing && !tc.earlierFix {
						move(t, r.pool, r.engine, "LEGION-208", TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
					}
					fact := fixCompletion(head.commit)
					fact.Task, fact.Entry, fact.Fix = "a", roleEntryOf(t, r.pool, r.engine, fact.Issue, fact.Role).Entry.Entry, 0

					r.fails(fixHead, "k-ci")
					r.readJob(intake.FixJobRead{Name: "unit", URL: fixPage})
					fixNumber, check := 1, "k-ci"
					if tc.earlierFix {
						// The route passed fix 1's entry before fix 1 ended and fix 2 raised it.
						fact.Entry, fact.Fix = r.latestFix().Entry, 1
						r.fixEnds(fixHead)
						r.fails(fixHead, "k-ci2")
						onStored(t, r.pool, r.engine, fact.Issue, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
							s, err := firstScope(ctx, tx, r.engine, issue)
							if err != nil {
								return err
							}
							pr, err := r.engine.scopePullRequest(ctx, tx, s)
							if err != nil {
								return err
							}
							if err := r.engine.transition(ctx, tx, s, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{}, pr, moveWhy{}); err != nil {
								return err
							}
							return r.engine.fixRule(ctx, tx, issue.Key)
						})
						if result := r.apply("read-fix-2", intake.FixJobRead{
							Key: fact.Issue, Generation: 1, Task: "a", Fix: 2, Name: "unit", URL: fixPage,
						}); result.Refusal != nil {
							t.Fatalf("the read of fix 2's job was refused: %+v", result.Refusal)
						}
						fixNumber, check = 2, "k-ci2"
					}

					before := issueOf(t, r.pool, r.engine, fact.Issue)
					task := taskOf(t, r.pool, r.engine, fact.Issue)
					row := roleRowOf(t, r.pool, r.engine, fact.Issue, fact.Role)
					entryRun := roleEntryOf(t, r.pool, r.engine, fact.Issue, fact.Role)
					entry := entryRun.Entry.Entry
					fix := r.latestFix()
					pr := recordedPR(t, r.pool, fact.Issue)
					if before.Phase != tc.at || before.RunningFix != fixNumber ||
						fix.Fix != fixNumber || fix.State != record.FixRunning || fix.Check != check ||
						fix.Head != fixHead || pr.HeadSHA != fixHead || entry != fix.Entry || fact.Entry == 0 || entry <= fact.Entry {
						t.Fatalf("before the stale completion: issue %+v, fix %+v, row %+v on entry %d, pull request %+v; want %s beside fix %d for %s at %s, above the completion's entry %d",
							before, fix, row, entry, pr, tc.at, fixNumber, check, fixHead, fact.Entry)
					}

					const id = "completion-read-before-fix"
					result := r.apply(id, fact)
					if refusalCode(result) != intake.StaleEntryCode || result.Refusal.Status != 409 || !result.Unspent || result.Duplicate || processed(t, r.pool, id) {
						t.Fatalf("the stale completion = %+v (refusal %+v), want HANDOFF_STALE_ENTRY, unspent and unmarked", result, result.Refusal)
					}
					assertNames(t, "the entry refusal", result.Refusal.Message, []string{
						fmt.Sprintf("%s handed the implementer phase implementing again: this completion is of entry %d, which is %d behind the entry %d the phase is on",
							fact.Issue, fact.Entry, entry-fact.Entry, entry),
						fmt.Sprintf("the entry the phase is on is fix %d of the task, for check %s failed at head %s", fixNumber, check, fixHead),
						fmt.Sprintf("this completion is at commit %s while the pull request the record holds is at head %s", head.commit, pr.HeadSHA),
						intake.StaleEntryInstruction,
					})
					if after := issueOf(t, r.pool, r.engine, fact.Issue); !reflect.DeepEqual(after, before) {
						t.Fatalf("the refused completion changed the issue: %+v, want %+v", after, before)
					}
					if after := taskOf(t, r.pool, r.engine, fact.Issue); !reflect.DeepEqual(after, task) {
						t.Fatalf("the refused completion changed the task: %+v, want %+v", after, task)
					}
					if after := roleRowOf(t, r.pool, r.engine, fact.Issue, fact.Role); !reflect.DeepEqual(after, row) {
						t.Fatalf("the refused completion changed the implementer's row: %+v, want %+v", after, row)
					}
					if after := roleEntryOf(t, r.pool, r.engine, fact.Issue, fact.Role); after.Ref != entryRun.Ref || after.Entry != entryRun.Entry {
						t.Fatalf("the refused completion changed the implementer's entry: run %+v at entry %+v, want run %+v at entry %+v", after.Ref, after.Entry, entryRun.Ref, entryRun.Entry)
					}
					if after := r.latestFix(); !reflect.DeepEqual(after, fix) {
						t.Fatalf("the refused completion changed the fix: %+v, want %+v", after, fix)
					}

					current := fixCompletion(fixHead)
					current.Task, current.Entry, current.Fix = fact.Task, entry, fixNumber
					current.HandoffRecord = fixRecord + "-current"
					if result := r.apply("current-fix-completion", current); result.Refusal != nil || result.Duplicate || result.Unspent {
						t.Fatalf("the current entry's completion = %+v (refusal %+v), want it taken", result, result.Refusal)
					}
					r.assertFixEnded("passed", fixHead, false, 0)
					assertPhase(t, r.pool, tc.at)
					if after := roleRowOf(t, r.pool, r.engine, fact.Issue, fact.Role); roleEntryOf(t, r.pool, r.engine, fact.Issue, fact.Role).Entry.Entry != entry ||
						after.HandoffRecord != current.HandoffRecord || after.HandoffCommit != current.Commit || !after.Completed() {
						t.Fatalf("the current entry's completion left the implementer's row %+v, want entry %d completed at %s with %s",
							after, entry, current.Commit, current.HandoffRecord)
					}
				})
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
// task at step 2. The issue is held for its stopped task, where the tester works no phase, so the
// tester's completion of entry `first` is refused HANDOFF_NOT_CURRENT_PHASE, unspent, and writes
// nothing: not the TASK_STOPPED a late report of the step the stop ended is answered with, which
// is spent and writes the report's record as the row's last one (spendLateHandoff) over the run
// of entry `second`. The controls, the completion of entry `second` and one of no entry, are the
// late reports of the step the stop ended, and are answered so.
func TestACompletionOfAnEntryRaisedBeforeItsTaskStoppedIsNotAnsweredAsLate(t *testing.T) {
	t.Parallel()
	const stopped = "task a of LEGION-208 was stopped by its owner. Step 2 (tester) has ended. This report moved nothing. dispatch steps --issue LEGION-208 shows how that run ended."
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
			result := apply("late", report)
			if tc.late {
				assertLateReport(t, pool, engine, claim.RoleTester, result, "TASK_STOPPED", stopped+usedTail, "test-1", before)
				if result.Unspent {
					t.Fatalf("the late report of entry %d, the stop's entry %d, was left unspent, want it spent", report.Entry, second)
				}
				return
			}
			assertLateReport(t, pool, engine, claim.RoleTester, result, "HANDOFF_NOT_CURRENT_PHASE",
				"the tester does not run phase held of LEGION-208; this completion changed nothing", "", before)
			if !result.Unspent {
				t.Fatalf("the refused completion of entry %d, the stop's entry %d, was spent, want it unspent", report.Entry, second)
			}
		})
	}
}
