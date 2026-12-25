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

func inFactTx(t *testing.T, pool *pgxpool.Pool, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.TransactScoped(t.Context(), testpg.ForProject(pool), "the test's fact", treelock.Exclusive(), write); err != nil {
		t.Fatal(err)
	}
}

const (
	waitTesterIssue = "LEGION-209"
	waitTesterEntry = 3
)

func waitTesterClock() time.Time { return time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC) }

func seedWaitTester(t *testing.T, pool *pgxpool.Pool) record.Run {
	t.Helper()
	at := waitTesterClock()
	issue := record.Issue{Key: waitTesterIssue, Tree: waitTesterIssue, Project: "LEGION",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "a worker declaring a wait",
		Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "U"}
	seedAt(t, pool, issue, issue.Phase)
	seedSlot(t, pool, record.Slot{Issue: issue.Key, Index: 0, AdmittedAt: at})
	token := wakeTokenOf(t, issue.Key, claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: token})
	seedEntry(t, pool, issue.Key, claim.RoleTester, record.RunEntry{Entry: waitTesterEntry, Task: "Test the change."}, at.Add(-2*time.Hour))
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, given_entry, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, 'tester', 1, 'ses', '/sessions/ses.jsonl', 'ready', $3, 0, 0, 0, 0)`,
		token, issue.Key, waitTesterEntry); err != nil {
		t.Fatalf("seed the tester's claim of %s: %v", issue.Key, err)
	}
	return claimRunOf(t, pool, issue.Key, issue.Generation, token)
}

func TestDeclaredWaitTimeStartsTheClaimButAReplacedTimeSendsNothing(t *testing.T) {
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
	starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].WaitID != second.Wait.ID ||
		!strings.Contains(starts[0].Task, second.Wait.ID) || !strings.Contains(starts[0].Task, second.Wait.WaitingOn) {
		t.Fatalf("start rows = %+v, want the implementer's one time task, fenced on and naming wait %s", starts, second.Wait.ID)
	}
	kept := runWaitOf(t, rig.pool, run.Ref)
	if kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != "its time came" {
		t.Fatalf("the time task left its wait standing: %+v", kept.Wait)
	}
}

func TestDeclaredWaitTimeQueuesTheTaskOfAClaimNeverReleased(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateWorking, supervise.StateIdle} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			token := wakeToken(t, claim.RoleImplementer)
			made, err := rig.pool.Exec(t.Context(), `update claims set state = $2 where token = $1`,
				string(token), string(state))
			if err != nil || made.RowsAffected() != 1 {
				t.Fatalf("make the implementer's claim live: %d rows, %v", made.RowsAffected(), err)
			}
			run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, token)
			wait := declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "live-time", wakeAt)
			rig.clock.now = wait.Wait.WakeAt
			applyWaitFacts(t, rig.pool, rig.engine, "live-time-due", intake.WaitDue{Issue: "LEGION-208", ID: wait.Wait.ID})
			starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")
			if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].WaitID != wait.Wait.ID ||
				!strings.Contains(starts[0].Task, wait.Wait.ID) || !strings.Contains(starts[0].Task, wait.Wait.WaitingOn) {
				t.Fatalf("start rows = %+v, want the %s implementer's one time task, fenced on and naming wait %s", starts, state, wait.Wait.ID)
			}
			kept := runWaitOf(t, rig.pool, run.Ref)
			if kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != "its time came" {
				t.Fatalf("the %s claim's time task left its wait standing: %+v", state, kept.Wait)
			}
		})
	}
}

func TestDeclaredWaitSendGuardDistinguishesTakenWorkFromNewWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		delivery supervise.Delivery
		holds    bool
	}{
		{"same taken entry", supervise.Delivery{ID: "outbox:old", Entry: waitTesterEntry}, true},
		{"death in the taken task's first turn", supervise.Delivery{ID: "outbox:taken", Entry: waitTesterEntry, Interrupted: true}, true},
		{"the taken task of no entry sent again", supervise.Delivery{ID: "taken-delivery"}, true},
		{"relaunch sentence", supervise.Delivery{ID: "relaunch:notice"}, true},
		{"owed newer entry", supervise.Delivery{ID: "outbox:new", Entry: waitTesterEntry + 1}, false},
		{"operator task with no entry", supervise.Delivery{ID: "operator-task"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := seedWaitTester(t, pool)
			run = declareWaitOn(t, pool, engine, run, "ses", "send-wait", waitTesterClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				c := supervise.Claim{Token: run.Claim, Issue: waitTesterIssue, Role: claim.RoleTester, Session: "ses"}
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
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := seedWaitTester(t, pool)
			run = declareWaitOn(t, pool, engine, run, "ses", "lifecycle-wait", waitTesterClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				ctx = engine.OpenFact(ctx)
				records := record.NewStore()
				issue, err := records.Issue(ctx, tx, waitTesterIssue)
				if err != nil {
					return err
				}
				switch name {
				case "completion":
					rows, err := records.Phases(ctx, tx, waitTesterIssue)
					if err != nil {
						return err
					}
					row, _ := record.StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Position())
					row.Issue, row.HandoffRecord = waitTesterIssue, "test-result"
					if err := records.PutPhase(ctx, tx, row); err != nil {
						return err
					}
				case "held":
					if err := recordtest.SeedHeldTask(ctx, tx, run.Ref.Task(), record.HoldEscalated); err != nil {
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
					until := waitTesterClock().Add(time.Hour)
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
						Claim: run.Claim, StartedAt: waitTesterClock(), Entry: record.RunEntry{Entry: run.Entry.Entry + 1},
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
			engine := testEngine(config.DesignGateRootIssues, nil)
			run := seedWaitTester(t, pool)
			run = declareWaitOn(t, pool, engine, run, "ses", "enqueue-wait", waitTesterClock())
			inFactTx(t, pool, func(ctx context.Context, tx pgx.Tx) error {
				start := record.SuperviseRequest{Op: "start", Tree: waitTesterIssue, Role: claim.RoleTester,
					Generation: 1, Phase: phase.Testing, Task: "the new task", ResumeTask: resume}
				if !resume {
					start.Entry = waitTesterEntry + 1
				}
				return StartOrOwe(ctx, tx, record.NewStore(), waitTesterIssue, start, waitTesterClock())
			})
			kept := runWaitOf(t, pool, run.Ref)
			if (kept.Wait.EndedAt == nil) != resume {
				t.Fatalf("resume %t left wait %+v", resume, kept.Wait)
			}
			rows := outboxOf(t, pool, string(record.OutboxKindSupervise))
			if len(rows) != 1 {
				t.Fatalf("supervise rows = %+v, want exactly one", rows)
			}
			task, ok := rows[0].payload["task"].(string)
			if rows[0].issue != waitTesterIssue || !ok || !strings.Contains(task, "the new task") {
				t.Fatalf("the start was lost while deciding its wait: %+v", rows)
			}
		})
	}
}

func TestAWaitDeclaredBeforeAStopWakesNoAgentAfterTheStopOrTheResume(t *testing.T) {
	t.Parallel()
	const child = "LEGION-209"
	for _, stop := range []struct {
		name     string
		labelled bool
		status   string
	}{
		{"a person's backlog", true, "backlog"},
		{"the removal of the legion label", false, "in_progress"},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			root := "LEGION-208"
			seedTreeLifecycle(t, rig.pool, root)
			seedAt(t, rig.pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: root, Parent: &root, Project: "LEGION", Title: "child", Phase: phase.Implementing, Generation: wakeIssueGeneration,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true}, phase.Implementing)
			seedWakeClaimOf(t, rig.pool, child, claim.RoleImplementer, "session-child-implementer", wakeIssueGeneration)
			run := claimRunOf(t, rig.pool, child, wakeIssueGeneration, wakeTokenOf(t, child, claim.RoleImplementer))
			wait := declareWaitOn(t, rig.pool, rig.engine, run, "session-child-implementer", "wait-across-the-stop", wakeAt)

			applyWaitFacts(t, rig.pool, rig.engine, "the-stop", intake.DispatchIssue{Key: child, ResolvedRepo: "sjawhar/legion", Seq: 2,
				Type: "issue.updated", Status: stop.status, Title: "child", Parent: root, Rank: "V", HandedOver: stop.labelled, PersonActor: "smoke"})
			ended := runWaitOf(t, rig.pool, run.Ref)
			if ended.Wait == nil || ended.Wait.EndedAt == nil {
				t.Fatalf("the wait after %s = %+v, want it ended by the stop", stop.name, ended.Wait)
			}

			rig.clock.now = wait.Wait.WakeAt
			applyWaitFacts(t, rig.pool, rig.engine, "due-after-the-stop", intake.WaitDue{Issue: child, ID: wait.Wait.ID})
			if starts := superviseRowsOf(t, rig.pool, child, "start"); len(starts) != 0 {
				t.Fatalf("the wait's time after %s queued %+v, want no start: the stop ended the wait (cause %q)", stop.name, starts, ended.Wait.EndCause)
			}

			if stop.status == "backlog" {
				applyWaitFacts(t, rig.pool, rig.engine, "child-todo", intake.DispatchIssue{Key: child, ResolvedRepo: "sjawhar/legion", Seq: 3,
					Type: "issue.updated", Status: "todo", Title: "child", Parent: root, Rank: "V", HandedOver: true, PersonActor: "smoke"})
			} else {
				applyWaitFacts(t, rig.pool, rig.engine, "child-away", intake.DispatchIssue{Key: child, ResolvedRepo: "sjawhar/legion", Seq: 3,
					Type: "issue.updated", Status: "backlog", Title: "child", Parent: root, Rank: "V", PersonActor: "smoke"})
				applyWaitFacts(t, rig.pool, rig.engine, "child-todo", intake.DispatchIssue{Key: child, ResolvedRepo: "sjawhar/legion", Seq: 4,
					Type: "issue.updated", Status: "todo", Title: "child", Parent: root, Rank: "V", HandedOver: true, PersonActor: "smoke"})
			}
			if got := issueRecord(t, rig.pool, child); got.Phase == phase.Done || got.Generation != wakeIssueGeneration+1 {
				t.Fatalf("premise: %s after a person's todo stands at %s, generation %d; want it re-entered at generation %d", child, got.Phase,
					got.Generation, wakeIssueGeneration+1)
			}
			resumed := len(superviseRowsOf(t, rig.pool, child, "start"))
			applyWaitFacts(t, rig.pool, rig.engine, "due-after-the-resume", intake.WaitDue{Issue: child, ID: wait.Wait.ID})
			if starts := superviseRowsOf(t, rig.pool, child, "start"); len(starts) != resumed {
				t.Fatalf("the old wait's time after the resume queued %+v, want no start beyond the re-entry's own %d", starts[resumed:], resumed)
			}
		})
	}
}
