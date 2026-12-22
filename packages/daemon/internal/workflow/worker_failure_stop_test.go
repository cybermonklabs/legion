package workflow

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAWorkerFailureDoesNotHandOffAWaitingSiblingBelowBacklog(t *testing.T) {
	t.Parallel()
	const (
		root   = "LEGION-208"
		middle = "LEGION-209"
		issue  = "LEGION-210"
		role   = claim.RoleImplementer
		entry  = 11
	)
	for _, tc := range []struct {
		name, ancestorStatus string
		wantWait             record.StepWait
		wantObligation       string
		wantStarts           int
		wantReturn           int
	}{
		{"known middle ancestor in backlog", "backlog", record.StepWaitAgent, "start", 0, 0},
		{"the same waiter with no actual stop", "in_progress", record.StepWaitNone, "step", 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _ := waitEngine()
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "sjawhar/legion",
				GitHubRepo: "sjawhar/legion", DefaultBranch: "main", Title: root, Generation: 1, Status: "in_progress"}, phase.Admitted)
			seedBeneath(t, pool, middle, root, root, phase.Admitted, tc.ancestorStatus)
			seedBeneath(t, pool, issue, root, middle, phase.Implementing, "in_progress")
			seedTreeLifecycle(t, pool, root)
			seedKeyed(t, pool, issue, 1,
				keyedTask{id: "a", steps: []string{"implementer:a"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "c", steps: []string{"implementer:k"}, state: record.TaskWaiting},
				keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
			worker := agentClaim(t, issue, "a")
			seedRunAt(t, pool, issue, 1, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 1}, worker,
				record.RunEntry{Entry: entry}, engine.Now(), true)
			coreWait(t, pool, engine, issue, "c", stepPlace(1), role)

			// Free c's agent without asking the core to settle. The failure fact is the next
			// settlement that can hand the already-open start to c.
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, issue, 1, "b"), stepPlace(1), record.TaskDone)
			})
			standAsRows(t, pool, issue)
			if count := len(startsOfTask(t, pool, issue, role, "c")); count != 0 {
				t.Fatalf("the fixture queued %d starts for c before the failure fact", count)
			}

			ctx := t.Context()
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			failed, err := st.AdmitClaim(ctx, supervise.Claim{Token: worker, Project: "legion", Tree: root, Issue: issue, Role: role,
				Generation: 71, State: supervise.StateFailed, FailureCause: supervise.CauseDied, Failure: "the process died",
				ServingGeneration: 1, GivenEntry: entry, ServedEntry: entry})
			if err != nil {
				t.Fatal(err)
			}
			mustTake(t, "the worker failure", applyFacts(t, pool, engine)("failed-worker-above-waiter",
				intake.ClaimFailedOf(failed, supervise.Limits{})))
			notices := noticesOfKind(t, pool, issue, "worker-died")
			if len(notices) != 1 || notices[0].Failure == nil || notices[0].Failure.Cause != "died" || notices[0].Failure.Detail != "the process died" {
				t.Fatalf("worker-died notices = %+v; want the one exact failure of a", notices)
			}
			var result string
			var returnedTo int
			if err := pool.QueryRow(ctx, `select fx #>> '{Workflow,Step,Result}', (fx #>> '{Workflow,Step,ReturnedTo}')::int
				from core_events, jsonb_array_elements(effects) as fx where core = 'workflow' and subject = $1 and key = $2
				and fx #>> '{Workflow,Kind}' = 'end_step' and fx #>> '{Workflow,Step,Task}' = 'a'`,
				issue, fmt.Sprintf("worker-failed:%s:%d", failed.Token, failed.Generation)).Scan(&result, &returnedTo); err != nil {
				t.Fatalf("read a's failed run and its next-step decision: %v", err)
			}
			if result != "failed" || returnedTo != tc.wantReturn {
				t.Fatalf("a's run ended %q returning to %d; want failed returning to %d", result, returnedTo, tc.wantReturn)
			}
			assertWaits(t, tasksOf(t, pool, engine, issue), "c", stepPlace(1), tc.wantWait)
			if kinds := obligationsOf(t, pool, issue, "c"); !slices.Equal(kinds, []string{tc.wantObligation}) {
				t.Fatalf("c's open obligations = %v, want [%s]", kinds, tc.wantObligation)
			}
			if count := len(startsOfTask(t, pool, issue, role, "c")); count != tc.wantStarts {
				t.Fatalf("c has %d queued starts after a's failure, want %d", count, tc.wantStarts)
			}
		})
	}
}

// A daemon's restart respects the same ordinary linger fence. The recovery
// executor turns that refusal into the failed run's workflow decision.
func TestADaemonRecoveryRestartRefusesAnOpenChildUnderLegacyLinger(t *testing.T) {
	t.Parallel()
	const (
		root  = "LEGION-208"
		issue = "LEGION-209"
		role  = claim.RoleImplementer
		entry = 11
	)
	for _, tc := range []struct {
		name, rootStatus string
		linger           bool
		asker            supervise.Asker
		refusal          string
		wantRecovery     bool
	}{
		{"daemon under legacy linger", "done", true, supervise.AskedByDaemon, "TREE_LINGERING", false},
		{"operator under legacy linger", "done", true, supervise.AskedByOperator, "TREE_LINGERING", false},
		{"daemon under actual backlog", "backlog", true, supervise.AskedByDaemon, "PHASE_NOT_RESTARTED", false},
		{"daemon without linger", "in_progress", false, supervise.AskedByDaemon, "", true},
		{"ordinary fresh retry", "in_progress", false, supervise.AskedByOperator, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _ := waitEngine()
			parent := record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "sjawhar/legion",
				GitHubRepo: "sjawhar/legion", DefaultBranch: "main", Title: root, Generation: 1, Status: tc.rootStatus}
			at := phase.Admitted
			if tc.linger {
				parent.LingerUntil = new(engine.Now())
				at = phase.Done
			}
			seedAt(t, pool, parent, at)
			seedBeneath(t, pool, issue, root, root, phase.Implementing, "in_progress")
			seedTreeLifecycle(t, pool, root)
			worker := wakeTokenOf(t, issue, role)
			run := seedRunAt(t, pool, issue, 1, record.StepPlace{Task: "default", Kind: record.PlaceStep, Place: 2},
				worker, record.RunEntry{Entry: entry}, engine.Now(), true)
			result := applyFacts(t, pool, engine)("phase-recovery-restart", intake.RestartPhase{
				Issue: issue, Role: role, Claim: worker, FreshSession: true, Asker: tc.asker,
			})
			starts := superviseRowsOf(t, pool, issue, "start")
			if tc.refusal != "" {
				if result.Refusal == nil || result.Refusal.Code != tc.refusal || len(starts) != 0 {
					t.Fatalf("restart answered %+v and queued %+v, want %s and no start", result.Refusal, starts, tc.refusal)
				}
				return
			}
			mustTake(t, "restart its live worker", result)
			if len(starts) != 1 || !starts[0].FreshSession || starts[0].RecoveryRestart != tc.wantRecovery ||
				starts[0].Phase != phase.Implementing || starts[0].Entry != entry {
				t.Fatalf("phase starts = %+v, want one fresh resend of entry %d with recoveryRestart=%t", starts, entry, tc.wantRecovery)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				read, found, err := records.Run(t.Context(), tx, run.Ref)
				if err != nil {
					return err
				}
				if !found || read.Mark != record.RunOpen {
					return fmt.Errorf("the exact resent run is %s (found %t); want open after recovery settlement", read.Mark, found)
				}
				return nil
			})
		})
	}
}
