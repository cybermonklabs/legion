package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func claimRunOf(t *testing.T, pool *pgxpool.Pool, issue string, generation uint64, token claim.Token) record.Run {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = record.NewStore().RunOfClaim(t.Context(), tx, issue, generation, token)
		if err == nil && !found {
			t.Fatalf("no stored run of %s at %s generation %d", token, issue, generation)
		}
		return err
	})
	return run
}

func runWaitOf(t *testing.T, pool *pgxpool.Pool, ref record.StepRef) record.Run {
	t.Helper()
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var found bool
		var err error
		run, found, err = record.NewStore().Run(t.Context(), tx, ref)
		if err == nil && !found {
			t.Fatalf("the original stored run disappeared: %v", ref)
		}
		return err
	})
	return run
}

func applyWaitFacts(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) intake.Result {
	t.Helper()
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "test", id, fact, engine, admissionStub{}, WaitReconciler{Engine: engine})
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s: result %+v, error %v", id, result, err)
	}
	return result
}

func declareWaitOn(t *testing.T, pool *pgxpool.Pool, engine *Engine, run record.Run, session, id string, at time.Time) record.Run {
	t.Helper()
	result := applyWaitFacts(t, pool, engine, "declare:"+id, intake.WaitDeclared{
		Run: run.Ref, Claim: run.Claim, Session: session, ID: id, WaitingOn: "the remote check",
		At: at, WakeAt: at.Add(time.Hour), TakenEntry: run.Entry.Entry, TakenDelivery: "taken-delivery",
	})
	if result.Wait == nil || result.Wait.Ref != run.Ref || result.Wait.Wait == nil || result.Wait.Wait.ID != id {
		t.Fatalf("declaration did not keep its stored run: %+v", result.Wait)
	}
	return *result.Wait
}

// inFactTx runs write in a transaction with the commit scope a fact's own has (store.Transact),
// where every end of a wait runs in the daemon: the fact's settlement (WaitReconciler.SettleFact),
// the send guard's transaction (internal/daemon's waitHolds) and a start's enqueue, each of which
// logs the end at the commit (endRunWait).
func inFactTx(t *testing.T, pool *pgxpool.Pool, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), write); err != nil {
		t.Fatal(err)
	}
}

func TestWaitingRunsAreReconciledOnlyInTheHeldTrees(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	const treeA = "LEGION-208"
	issueB := seedSilence(t, pool, aSilentTester())
	rootA := issueB
	rootA.Key, rootA.Tree = treeA, treeA
	seedAt(t, pool, rootA, phase.Testing)
	memberA := rootA
	memberA.Key, memberA.Parent = "LEGION-210", new(treeA)
	seedAt(t, pool, memberA, phase.Testing)
	runA := seedEntry(t, pool, memberA.Key, claim.RoleTester, record.RunEntry{Entry: 1}, silenceStep())
	engine := testEngine(config.DesignGateRootIssues, nil)
	runB := claimRunOf(t, pool, issueB.Key, 1, silenceToken(t, claim.RoleTester))
	runB = declareWaitOn(t, pool, engine, runB, "ses", "wait-b", silenceClock())
	inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutRunWait(ctx, tx, runA.Ref, runA.Claim, record.RunWait{
			ID: "wait-a", WaitingOn: "the remote check", Session: "ses",
			DeclaredAt: silenceClock(), WakeAt: silenceClock().Add(time.Hour), TakenEntry: runA.Entry.Entry,
		}); err != nil {
			return err
		}
		for _, run := range []record.Run{runA, runB} {
			if _, ended, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			} else if !ended {
				t.Fatalf("fixture did not end the open run of %s", run.Ref.Issue())
			}
		}
		return nil
	})
	reconciler := WaitReconciler{Engine: engine}
	facts := testpg.ForProject(pool)
	result, err := intake.ApplyFact(t.Context(), facts, "test", "settle-tree-a",
		intake.WorkerSilent{Issue: treeA, Role: claim.RoleTester, Generation: 1, LastStep: silenceStep(), Bound: silenceBound},
		reconciler)
	if err != nil || result.Refusal != nil {
		t.Fatalf("settle the fact of %s: result %+v, error %v", treeA, result, err)
	}
	if wait := runWaitOf(t, pool, runB.Ref).Wait; wait == nil || wait.ID != "wait-b" || wait.EndedAt != nil {
		t.Fatalf("settling %s changed the wait in unheld tree %s: %+v", treeA, issueB.Tree, wait)
	}
	if wait := runWaitOf(t, pool, runA.Ref).Wait; wait == nil || wait.ID != "wait-a" || wait.EndedAt == nil || wait.EndCause != "run ended" {
		t.Fatalf("settling %s did not end the wait of its member %s: %+v", treeA, memberA.Key, wait)
	}

	if err := store.TransactScoped(t.Context(), facts, "settle without a tree key", treelock.None(), reconciler.SettleFact); err != nil {
		t.Fatal(err)
	}
	if wait := runWaitOf(t, pool, runB.Ref).Wait; wait == nil || wait.ID != "wait-b" || wait.EndedAt != nil {
		t.Fatalf("settling without a tree key changed the wait in %s: %+v", issueB.Tree, wait)
	}

	inFactTx(t, pool, reconciler.SettleFact)
	if wait := runWaitOf(t, pool, runB.Ref).Wait; wait == nil || wait.ID != "wait-b" || wait.EndedAt == nil || wait.EndCause != "run ended" {
		t.Fatalf("exclusive settlement did not end the wait in %s: %+v", issueB.Tree, wait)
	}
}

// seedSilence and applySilence drive the same stored run and sweep fact as the ordinary repair.
func TestADeclaredWaitStopsSilenceRepairUntilSessionNewsEndsIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedSilence(t, pool, aSilentTester())
	engine := testEngine(config.DesignGateRootIssues, nil)
	run := claimRunOf(t, pool, silenceIssue, 1, silenceToken(t, claim.RoleTester))
	run = declareWaitOn(t, pool, engine, run, "ses", "silence-wait", silenceClock())
	fact := aSilenceOf(claim.RoleTester, 1)
	if err := applySilence(t, pool, engine, fact); err != nil {
		t.Fatal(err)
	}
	if rows := silenceSuperviseRows(t, pool); len(rows) != 0 {
		t.Fatalf("silence interrupted the declared wait: %+v", rows)
	}
	if notices := noticesOfKind(t, pool, silenceIssue, workerSilentNotice); len(notices) != 0 {
		t.Fatalf("silence reported a waiting worker: %+v", notices)
	}
	applyWaitFacts(t, pool, engine, "session-news", intake.WaitNews{
		Issue: silenceIssue, Claim: run.Claim, Session: "ses", ID: run.Wait.ID,
	})
	// The held fact is unspent: the same sweep identity must work once its wait ends.
	if err := applySilence(t, pool, engine, fact); err != nil {
		t.Fatal(err)
	}
	rows := silenceSuperviseRows(t, pool)
	if len(rows) != 1 || !rows[0].resumeTask || rows[0].task == "" {
		t.Fatalf("the ended wait still blocked ordinary silence repair: %+v", rows)
	}
}

func TestNewsWakesEndDeclaredWaitsAndQueueTheirOwnTasks(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"CI settlement", "role message", "session message"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			token := wakeToken(t, claim.RoleImplementer)
			run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, token)
			run = declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "wake-wait", wakeAt)
			var fact intake.Fact
			var kind, named string
			switch name {
			case "CI settlement":
				fact, kind, named = settlement("head1", "build"), pods.WakeChecks, "head1"
			case "role message":
				fact = intake.ListenerWake{Kind: intake.ListenerWakeRole, Role: string(token), At: wakeAt, Report: "role-news"}
				kind, named = pods.WakeRoleMessage, "role topic"
			case "session message":
				fact = intake.ListenerWake{Kind: intake.ListenerWakeAgent, Session: "session-implementer", At: wakeAt, Report: "session-news"}
				kind, named = pods.WakeAgentMessage, "sent to your session"
			}
			applyWaitFacts(t, rig.pool, rig.engine, "wake-news", fact)
			oneWake(t, rig.pool, claim.RoleImplementer, kind, named)
			kept := runWaitOf(t, rig.pool, run.Ref)
			if kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != "wake: "+kind {
				t.Fatalf("%s queued its task but left the wait standing: %+v", name, kept.Wait)
			}
		})
	}
}

func TestADeclaredWaitHoldsAnAlreadyArmedBackstopUntilTheWaitEnds(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	token := wakeToken(t, claim.RoleImplementer)
	id := armBackstop(t, rig.pool, claim.RoleImplementer, wakeAt.Add(-time.Minute))
	run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, token)
	run = declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "backstop-wait", wakeAt)
	fact := intake.PodBackstopDue{ID: id, Issue: "LEGION-208", Claim: token, Role: claim.RoleImplementer}
	result := applyWaitFacts(t, rig.pool, rig.engine, "backstop-due", fact)
	if !result.Unspent || backstopFired(t, rig.pool, id) || len(wakeStarts(t, rig.pool)) != 0 {
		t.Fatal("an already armed backstop fired or woke the declared-wait worker")
	}
	applyWaitFacts(t, rig.pool, rig.engine, "backstop-news", intake.WaitNews{
		Issue: "LEGION-208", Claim: token, Session: "session-implementer", ID: run.Wait.ID,
	})
	applyWaitFacts(t, rig.pool, rig.engine, "backstop-due", fact)
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeBackstop, "backstop")
}

func TestDeclaredWaitTimeWakesTheReleasedClaimButAReplacedTimeSendsNothing(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	token := wakeToken(t, claim.RoleImplementer)
	run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, token)
	first := declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "first-time", wakeAt)
	second := declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "second-time", wakeAt)
	rig.clock.now = second.Wait.WakeAt
	applyWaitFacts(t, rig.pool, rig.engine, "first-time-due", intake.WaitDue{Issue: "LEGION-208", ID: first.Wait.ID})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("a replaced wait sent a time task: %+v", starts)
	}
	applyWaitFacts(t, rig.pool, rig.engine, "second-time-due", intake.WaitDue{Issue: "LEGION-208", ID: second.Wait.ID})
	start := oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleImplementer, pods.WakeWaitTime, second.Wait.ID, second.Wait.WaitingOn)
	if start.WaitID != second.Wait.ID {
		t.Fatalf("the released claim's time task lost its declaration fence: %+v", start)
	}
	kept := runWaitOf(t, rig.pool, run.Ref)
	if kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != "its time came" {
		t.Fatalf("the time wake left its wait standing: %+v", kept.Wait)
	}
}

func TestDeclaredWaitSendGuardDistinguishesTakenWorkFromNewWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		delivery supervise.Delivery
		holds    bool
	}{
		{"same taken entry", supervise.Delivery{ID: "outbox:old", Entry: silenceEntry}, true},
		{"death in the taken task's first turn", supervise.Delivery{ID: "outbox:taken", Entry: silenceEntry, Interrupted: true}, true},
		{"the taken task of no entry sent again", supervise.Delivery{ID: "taken-delivery"}, true},
		{"relaunch sentence", supervise.Delivery{ID: "relaunch:notice"}, true},
		{"owed newer entry", supervise.Delivery{ID: "outbox:new", Entry: silenceEntry + 1}, false},
		{"operator task with no entry", supervise.Delivery{ID: "operator-task"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedSilence(t, pool, aSilentTester())
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := claimRunOf(t, pool, silenceIssue, 1, silenceToken(t, claim.RoleTester))
			run = declareWaitOn(t, pool, engine, run, "ses", "send-wait", silenceClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				c := supervise.Claim{Token: run.Claim, Issue: silenceIssue, Role: claim.RoleTester, Session: "ses"}
				id, holds, err := engine.WaitHoldsSend(ctx, tx, c, tc.delivery)
				if err != nil {
					return err
				}
				if id != run.Wait.ID || holds != tc.holds {
					t.Fatalf("send %s = %q, held %t, want %q held %t", tc.name, id, holds, run.Wait.ID, tc.holds)
				}
				if !holds {
					return engine.EndWaitAtSend(ctx, tx, c, tc.delivery, id)
				}
				return nil
			})
			kept := runWaitOf(t, pool, run.Ref)
			if (kept.Wait.EndedAt == nil) != tc.holds {
				t.Fatalf("send %s left wait %+v", tc.name, kept.Wait)
			}
		})
	}
}

func TestDeclaredWaitSettlementFollowsTheStoredRunsLifecycle(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unchanged", "completion", "held", "phase changed", "left workflow", "tree lingers", "fresh session", "run ended"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedSilence(t, pool, aSilentTester())
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := claimRunOf(t, pool, silenceIssue, 1, silenceToken(t, claim.RoleTester))
			run = declareWaitOn(t, pool, engine, run, "ses", "lifecycle-wait", silenceClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				ctx = engine.OpenFact(ctx)
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, silenceIssue)
				if err != nil {
					return err
				}
				switch name {
				case "completion":
					rows, err := records.Phases(ctx, tx, silenceIssue)
					if err != nil {
						return err
					}
					row, _ := record.StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Position())
					row.Issue, row.HandoffRecord = silenceIssue, "test-result"
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				case "held":
					if err := records.HoldTask(ctx, tx, run.Ref.Task(), record.HoldEscalated); err != nil {
						return err
					}
				case "phase changed":
					if err := records.MoveTask(ctx, tx, run.Ref.Task(), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
						return err
					}
					if err := engine.WriteIssue(ctx, tx, *issue); err != nil {
						return err
					}
				case "left workflow":
					issue.Status = "backlog"
					if err := recordtest.WriteIssue(ctx, tx, records, *issue); err != nil {
						return err
					}
				case "tree lingers":
					until := silenceClock().Add(time.Hour)
					issue.LingerUntil = &until
					if err := recordtest.WriteIssue(ctx, tx, records, *issue); err != nil {
						return err
					}
				case "fresh session":
					if _, err := tx.Exec(ctx, "update claims set session = 'new-session' where token = $1", string(run.Claim)); err != nil {
						return err
					}
				case "run ended":
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				if name == "phase changed" {
					if err := engine.SettleFact(ctx, tx); err != nil {
						return err
					}
				}
				return (WaitReconciler{Engine: engine}).SettleFact(ctx, tx)
			})
			kept := runWaitOf(t, pool, run.Ref)
			if kept.Wait == nil || kept.Wait.ID != run.Wait.ID {
				t.Fatalf("%s lost the original declaration: %+v", name, kept.Wait)
			}
			if name == "unchanged" {
				if kept.Wait.EndedAt != nil {
					t.Fatalf("unchanged work ended its wait: %+v", kept.Wait)
				}
				return
			}
			if kept.Wait.EndedAt == nil || kept.Wait.EndCause == "" {
				t.Fatalf("%s left the old run's wait standing: %+v", name, kept.Wait)
			}
			if name == "run ended" {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					next, err := record.NewStore().StartRun(t.Context(), tx, run.Ref.Task(), run.Ref.Place().TaskPlace(), record.RunStart{
						Claim: run.Claim, StartedAt: silenceClock(), Entry: record.RunEntry{Entry: run.Entry.Entry + 1},
						Record: func(ref record.StepRef) record.StepRecord {
							kept := run.Kept
							kept.ID = StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts())
							return kept
						},
					})
					if err == nil && (next.Wait != nil || next.Ref == run.Ref) {
						t.Fatalf("the next run inherited the old wait: %+v", next)
					}
					return err
				})
			}
		})
	}
}

func TestAResumeStartKeepsTheWaitButAnOwedNewEntryEndsItAtEnqueue(t *testing.T) {
	t.Parallel()
	for _, resume := range []bool{true, false} {
		t.Run(map[bool]string{true: "resume", false: "new entry"}[resume], func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedSilence(t, pool, aSilentTester())
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := claimRunOf(t, pool, silenceIssue, 1, silenceToken(t, claim.RoleTester))
			run = declareWaitOn(t, pool, engine, run, "ses", "enqueue-wait", silenceClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				// A tester's start of its testing phase, as the daemon's starts of a phase worker
				// name the phase they start (startOrOwe refuses one that names none).
				start := record.SuperviseRequest{Op: "start", Tree: silenceIssue, Role: claim.RoleTester,
					Generation: 1, Phase: phase.Testing, Task: "the new task", ResumeTask: resume}
				if !resume {
					start.Entry = silenceEntry + 1
				}
				return StartOrOwe(ctx, tx, record.NewStore(), silenceIssue, start, silenceClock())
			})
			kept := runWaitOf(t, pool, run.Ref)
			if (kept.Wait.EndedAt == nil) != resume {
				t.Fatalf("resume %t left wait %+v", resume, kept.Wait)
			}
			rows := silenceSuperviseRows(t, pool)
			if len(rows) != 1 || !strings.Contains(rows[0].task, "the new task") {
				t.Fatalf("the start was lost while deciding its wait: %+v", rows)
			}
		})
	}
}
