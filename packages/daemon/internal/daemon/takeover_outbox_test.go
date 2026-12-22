package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func putTakeoverTestManager(t *testing.T, pool *store.Pool, records record.Store, issue string, manager record.Manager) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutIssueManager(ctx, tx, issue, manager)
	}); err != nil {
		t.Fatalf("record manager of %s: %v", issue, err)
	}
}

func TestArchitectRetroWaitsForLateTakeoverForget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		returned bool
	}{
		{"managed elsewhere", false},
		{"management returned to the environment tree", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, moved := retroRunningTree(), retroClosedChild()
			destination := root
			destination.Key, destination.Tree = "LEGION-210", "LEGION-210"
			r := newRetroOutboxRig(t, []record.Issue{root, moved, destination})
			machine, token := r.claimOfSession(moved, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon, retroArchitectSession)
			run := r.openRetroAfterClose(moved, token)
			putTakeoverTestManager(t, r.pool, r.records, moved.Key, record.Manager{
				Tree: destination.Key, ManagedAway: true, Operation: uuid.NewString(), EndingSession: retroArchitectSession,
			})
			wantManager := destination.Key
			if tc.returned {
				// The second takeover must not clear the first takeover's still-pending forget.
				putTakeoverTestManager(t, r.pool, r.records, moved.Key, record.Manager{Tree: root.Key, Operation: uuid.NewString()})
				wantManager = root.Key
			}
			if got := readIssue(t, r.pool, moved.Key); got == nil || got.Tree != root.Key || got.ManagingTree() != wantManager {
				t.Fatalf("manager fixture = %+v, want environment %s under management of %s", got, root.Key, wantManager)
			}

			start := retroStart(t, moved, claim.RoleArchitect, run, 72)
			var waiting routineWaiting
			if err := r.runner.execute(r.ctx, start); !errors.As(err, &waiting) || !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("retro start before forget = %v, want a routine wait for the former architect's session", err)
			}
			machine.Wait()
			if held := machine.Claim(); held.Session != retroArchitectSession || held.LastStartRow == start.ID || held.Pending != nil ||
				len(r.rt.CallsOf("Resume")) != 0 || len(r.rt.CallsOf("Spawn")) != 0 {
				t.Fatalf("retro acted before the forget: claim %+v, runtime calls %+v", held, r.rt.Calls())
			}

			forget := mustOutboxRow(t, moved.Key, record.SuperviseRequest{
				Op: "forget_session", Tree: moved.Tree, Role: claim.RoleArchitect, Claim: token, Session: retroArchitectSession,
				Generation: moved.Generation,
			}, time.Now())
			forget.ID = 71
			if err := r.runner.execute(r.ctx, forget); err != nil {
				t.Fatalf("execute the delayed forget: %v", err)
			}
			if held := machine.Claim(); held.Session != "" || held.Abandoned.Session != retroArchitectSession {
				t.Fatalf("forget left claim %+v, want no session and the former architect recorded as abandoned", held)
			}
			if err := r.runner.execute(r.ctx, start); err != nil {
				t.Fatalf("retry retro after forget: %v", err)
			}
			machine.Wait()
			heldRetroTask(t, machine, start.ID, moved, run)
			spawns := r.rt.CallsOf("Spawn")
			if len(spawns) != 1 || spawns[0].Spec.Claim != token || spawns[0].Spec.ResumeSessionFile != "" || len(r.rt.CallsOf("Resume")) != 0 {
				t.Fatalf("the retro did not spawn a fresh architect after the forget: %+v", r.rt.Calls())
			}
		})
	}
}

func TestFormerArchitectCatchUpFinishesWithoutPublishing(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{false, true} {
		name := "same architect receives the catch-up"
		if moved {
			name = "former architect's catch-up finishes undelivered"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			root := noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architect := architectClaim(t, sup, root.Key, supervise.StateWorking)
			publisher := &hookPublisher{}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			notice := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, CatchUp: &record.CatchUp{Generation: root.Generation}}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, root.Key, notice, time.Now()))
			if moved {
				destination := root
				destination.Key, destination.Tree = "LEGION-4", "LEGION-4"
				putOutboxIssue(t, pool, records, destination)
				putTakeoverTestManager(t, pool, records, root.Key, record.Manager{Tree: destination.Key, ManagedAway: true, Operation: uuid.NewString()})
			}

			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatalf("run the due catch-up: %v", err)
			}
			if rows := outboxRows(t, pool); rows != 0 {
				t.Fatalf("outbox kept %d rows after trying the catch-up, want it finished, not waiting for a retry", rows)
			}
			sent := publisher.published()
			if moved {
				if len(sent) != 0 {
					t.Fatalf("sent a catch-up after its architect lost management: %+v", sent)
				}
			} else if len(sent) != 1 || sent[0].topic != notify.RoleTopicPrefix+string(architect) {
				t.Fatalf("sent %+v, want the catch-up to the unchanged architect %s", sent, architect)
			}
		})
	}
}

func TestClosingRootRetiresWhileItsEnvironmentStillHoldsTransferredWork(t *testing.T) {
	t.Parallel()
	root, moved := retroRunningTree(), retroClosedChild()
	until := time.Now().Add(-time.Minute)
	root.Phase, root.Status, root.LingerUntil = phase.Done, "done", &until
	moved.Phase, moved.Status = phase.Testing, "testing"
	destination := retroRunningTree()
	destination.Key, destination.Tree = "LEGION-210", "LEGION-210"
	r := newRetroOutboxRig(t, []record.Issue{root, moved, destination})
	putTakeoverTestManager(t, r.pool, r.records, moved.Key, record.Manager{
		Tree: destination.Key, ManagedAway: true, Operation: uuid.NewString(),
	})
	machine, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon)
	close := mustOutboxRow(t, root.Key, record.SuperviseRequest{
		Op: "tree_close", Tree: root.Key, Role: claim.RoleArchitect, Generation: root.Generation, Linger: root.Generation,
	}, time.Now())
	close.ID = 74
	if err := r.runner.execute(r.ctx, close); !errors.Is(err, store.ErrTakenOverEnvironment) {
		t.Fatalf("root close = %v, want cleanup to wait for the moved issue's environment", err)
	}
	stored, found, err := r.st.ReadClaim(r.ctx, token)
	if err != nil || !found || stored.State != supervise.StateRetired || machine.Claim().State != supervise.StateRetired {
		t.Fatalf("the old root's claim was not retired while cleanup waits: %+v (found %t, err %v)", stored, found, err)
	}
	var reserved bool
	if err := r.pool.QueryRow(r.ctx, `select cleanup_started from tree_lifecycles where project = 'legion' and tree = $1`, root.Key).
		Scan(&reserved); err != nil || reserved {
		t.Fatalf("the transferred work's environment was reserved for cleanup: %t, %v", reserved, err)
	}
}
