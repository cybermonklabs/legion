package daemon

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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
			if err := r.runner.execute(r.ctx, start); !wait.OnlyRoutine(err) || !errors.Is(err, wait.ErrWaiting) {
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

func TestSourceTreeCloseFinishesWhenTakeoverDestinationStops(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "done"} {
		t.Run(status, func(t *testing.T) {
			source, moved := retroRunningTree(), retroClosedChild()
			past, future := time.Now().Add(-time.Minute), time.Now().Add(time.Hour)
			source.Phase, source.Status, source.LingerUntil = phase.Done, "done", &past
			destination := retroRunningTree()
			destination.Key, destination.Tree = "LEGION-210", "LEGION-210"
			destination.Phase, destination.Status, destination.LingerUntil = phase.Done, status, &future
			moved.Parent = record.ParentOf(destination.Key)
			if status == "backlog" {
				moved.Phase, moved.Status = phase.Testing, "testing"
			}
			moved.Generation = 1
			r := newRetroOutboxRig(t, []record.Issue{source, moved, destination})
			r.rt.InPod = true
			if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", destination.Key, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("seed the receiving tree's lifecycle: %v", err)
			}
			engine := workflow.New(r.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
			r.runner.handlers = append(r.runner.handlers, engine)
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := recordUnjoinedTakeover(ctx, tx, r.records, moved, destination.Key); err != nil {
					return err
				}
				// Settle the last run once the destination has stopped, as the linger's stops do.
				if err := endTakeoverTestRuns(ctx, tx, r.records, moved.Key); err != nil {
					return err
				}
				return engine.JoinAfterTakeover(ctx, tx, []string{moved.Key}, nil)
			}); err != nil {
				t.Fatalf("settle the takeover with the receiving tree stopped: %v", err)
			}
			r.assertTakeoverEnvironment(moved, destination.Key)
			for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer} {
				enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, source.Key, record.SuperviseRequest{
					Op: "tree_close", Tree: source.Key, Role: role, Generation: source.Generation, Linger: source.Generation,
				}, past))
			}
			now := time.Now()
			r.runner.now = func() time.Time { return now }
			// Do not let the destination reserve its own cleanup. Two trees can each hold
			// a member managed by the other, so neither reservation can require the other.
			r.runner.hold = func(row record.OutboxRow) bool {
				return row.Issue == destination.Key && row.Kind == record.OutboxKindSupervise
			}
			drain := func() {
				t.Helper()
				if err := r.runner.RunOnce(r.ctx); err != nil {
					t.Fatalf("drain close rows: %v", err)
				}
			}
			drain()
			r.assertTakeoverSourceClose(source.Key, 2, false)
			worker, _ := r.claimOf(moved, claim.RoleTester, supervise.StateSuspended, supervise.SuspendedByDaemon)
			if _, err := r.pool.Exec(r.ctx, `update issues set linger_until = $2 where key = $1`, destination.Key, past); err != nil {
				t.Fatalf("expire the receiving tree's linger: %v", err)
			}
			now = now.Add(time.Minute)
			drain()
			r.assertTakeoverSourceClose(source.Key, 2, false)
			if _, err := intake.ApplyFact(r.ctx, r.pool, "outbox", workflow.LingerEventID(destination.Key, destination.Generation),
				intake.LingerExpired{Issue: destination.Key, Generation: destination.Generation}, engine); err != nil {
				t.Fatalf("close the receiving tree's linger: %v", err)
			}
			// Let the receiving tree retire the worker, then run the source close's backoff.
			for range 2 {
				now = now.Add(time.Minute)
				drain()
			}
			if got := worker.Claim().State; got != supervise.StateRetired {
				t.Fatalf("receiving tree's close left the old tester %s, want retired", got)
			}
			r.assertTakeoverEnvironment(moved, destination.Key)
			r.assertTakeoverSourceClose(source.Key, 0, true)
			var destinationReserved bool
			if err := r.pool.QueryRow(r.ctx, `select cleanup_started from tree_lifecycles
				where project = 'legion' and tree = $1`, destination.Key).Scan(&destinationReserved); err != nil || destinationReserved {
				t.Fatalf("receiving tree cleanup started=%t (%v), want no reservation", destinationReserved, err)
			}
		})
	}
}

func TestTakeoverDestinationLingerRemovesMovedHostWorkspace(t *testing.T) {
	t.Parallel()
	for _, laterLinger := range []bool{false, true} {
		name := "the closing linger still holds"
		if laterLinger {
			name = "the receiving root reopened and lingers again"
		}
		t.Run(name, func(t *testing.T) {
			source, moved := retroRunningTree(), retroClosedChild()
			past := time.Now().Add(-time.Minute)
			source.Phase, source.Status, source.LingerUntil = phase.Done, "done", &past
			destination := retroRunningTree()
			destination.Key, destination.Tree = "LEGION-210", "LEGION-210"
			destination.Phase, destination.Status, destination.LingerUntil = phase.Done, "done", &past
			moved.Generation, moved.Parent = 1, record.ParentOf(destination.Key)
			r := newRetroOutboxRig(t, []record.Issue{source, moved, destination})
			putTakeoverTestManager(t, r.pool, r.records, moved.Key, record.Manager{
				Tree: destination.Key, ManagedAway: true, Operation: uuid.NewString(),
			})
			worker, _ := r.claimOf(moved, claim.RoleTester, supervise.StateSuspended, supervise.SuspendedByDaemon)
			repo, err := moved.Repository()
			if err != nil {
				t.Fatal(err)
			}
			working, err := workspace.Location(r.runner.stateDir, repo, moved.Key)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(working.Dir, 0o700); err != nil {
				t.Fatalf("create the moved issue's host workspace: %v", err)
			}
			r.runner.acts = outboxActs{remove: func(_ context.Context, loc workspace.Workspace, _ sync.Locker) error {
				if loc.Dir != working.Dir {
					return nil
				}
				if state := worker.Claim().State; state != supervise.StateRetired {
					t.Fatalf("remove workspace while the old tester is %s, want retired", state)
				}
				return os.Remove(loc.Dir)
			}}
			legacy := mustOutboxRow(t, moved.Key, record.WorkspaceRemove{Tree: source.Key, Linger: source.Generation}, past)
			if err := r.runner.execute(r.ctx, legacy); err != nil {
				t.Fatalf("the former root's workspace row should finish without acting: %v", err)
			}
			engine := workflow.New(r.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
			if _, err := intake.ApplyFact(r.ctx, r.pool, "outbox", workflow.LingerEventID(destination.Key, destination.Generation),
				intake.LingerExpired{Issue: destination.Key, Generation: destination.Generation}, engine); err != nil {
				t.Fatalf("close the receiving tree's linger: %v", err)
			}
			var queued int
			if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'workspace_remove'`,
				moved.Key).Scan(&queued); err != nil || queued != 1 {
				t.Fatalf("receiving tree's linger queued %d workspace removals for the moved issue (%v), want one", queued, err)
			}
			now := time.Now()
			r.runner.now = func() time.Time { return now }
			drain := func() {
				t.Helper()
				now = now.Add(time.Minute)
				if err := r.runner.RunOnce(r.ctx); err != nil {
					t.Fatalf("drain the moved issue's close rows: %v", err)
				}
			}
			if laterLinger {
				destination.Generation++
				putOutboxIssue(t, r.pool, r.records, destination)
			} else {
				// A stacked check can first owe a workspace after the linger queued removal,
				// while it waits for its carrying merge and before any look is open.
				branch, base := workspace.Bookmark(moved.Key), workspace.Bookmark(destination.Key)
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					pr := record.PullRequest{Issue: moved.Key, Repo: moved.GitHubRepo, Number: 42,
						Branch: branch, Base: base, State: record.PullRequestMerged, MergedAt: past}
					if err := r.records.PutPullRequest(ctx, tx, pr); err != nil {
						return err
					}
					return r.records.SetStackedCheckWait(ctx, tx, moved.Key, branch, base, pr.MergedAt)
				}); err != nil {
					t.Fatalf("record a check waiting for its carrying merge: %v", err)
				}
				drain()
				if state := worker.Claim().State; state != supervise.StateRetired {
					t.Fatalf("old tester after the close = %s, want retired", state)
				}
				if _, err := os.Stat(working.Dir); err != nil {
					t.Fatalf("the moved issue's workspace was not kept for the pending check: %v", err)
				}
				check := openCheck(moved, "late-check-merge")
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := r.records.ClearStackedCheckWaits(ctx, tx, moved.Key); err != nil {
						return err
					}
					return r.records.PutProductionCheck(ctx, tx, check)
				}); err != nil {
					t.Fatalf("open the check on its carrying merge: %v", err)
				}
				drain()
				if _, err := os.Stat(working.Dir); err != nil {
					t.Fatalf("the moved issue's workspace was not kept for the open check: %v", err)
				}
				closed := time.Now()
				check.ClosedAt, check.Outcome, check.LookOpen = &closed, record.CheckNotRun, false
				putProductionCheck(t, r.pool, r.records, check)
			}
			for range 2 {
				drain()
			}
			if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'workspace_remove'`,
				moved.Key).Scan(&queued); err != nil || queued != 0 {
				t.Fatalf("after the drain, %d workspace removals for the moved issue are still queued (%v), want none", queued, err)
			}
			_, err = os.Stat(working.Dir)
			if laterLinger && err != nil {
				t.Fatalf("a stale linger row removed the moved issue's workspace: %v", err)
			}
			if !laterLinger && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the moved issue's workspace remains after its claims retired: %v", err)
			}
		})
	}
}

func TestQueuedWorkspaceRemovalRechecksAfterTheProvisionTurn(t *testing.T) {
	t.Parallel()
	root, member := retroRunningTree(), retroClosedChild()
	past := time.Now().Add(-time.Minute)
	root.Phase, root.Status, root.LingerUntil = phase.Done, "backlog", &past
	r := newRetroOutboxRig(t, []record.Issue{root, member})
	repo, err := member.Repository()
	if err != nil {
		t.Fatal(err)
	}
	working, err := workspace.Location(r.runner.stateDir, repo, member.Key)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(working.Dir, "reopened-work")
	entered, proceed := make(chan struct{}), make(chan struct{})
	finishProvision := sync.OnceFunc(func() { close(proceed) })
	defer finishProvision()
	r.runner.acts = outboxActs{
		provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			close(entered)
			<-proceed
			if err := os.MkdirAll(working.Dir, 0o700); err != nil {
				return workspace.Workspace{}, err
			}
			return working, os.WriteFile(marker, []byte("new work"), 0o600)
		},
		remove: func(_ context.Context, loc workspace.Workspace, _ sync.Locker) error {
			if loc.Dir != working.Dir {
				return nil
			}
			return os.Remove(marker)
		},
	}
	provisioned := make(chan error, 1)
	go func() {
		provisioned <- r.runner.provisionIn(t.Context(), member.Key, repo, member.DefaultBranch, false)
	}()
	testwait.Receive(t, "the provision to take the issue's turn", entered)

	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, member.Key,
		record.WorkspaceRemove{Tree: root.Key, Linger: root.Generation}, past))
	removed := make(chan error, 1)
	go func() { removed <- r.runner.RunOnce(t.Context()) }()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the old removal to wait for the same provision turn", func() bool {
		locks := &r.runner.provisions.issues
		locks.mu.Lock()
		defer locks.mu.Unlock()
		turn := locks.locks[working.Dir]
		return turn != nil && turn.users == 2
	})
	// The removal reached the turn while its linger was current. The provision finishes
	// for the reopened tree at the same workspace path before the old removal takes its turn.
	root.Generation++
	root.Phase, root.Status, root.LingerUntil = phase.Admitted, "todo", nil
	putOutboxIssue(t, r.pool, r.records, root)
	finishProvision()
	if err := testwait.Receive(t, "the reopened worker's workspace provision", provisioned); err != nil {
		t.Fatalf("provision: %v", err)
	}
	if err := testwait.Receive(t, "the old workspace removal to finish without acting", removed); err != nil {
		t.Fatalf("finish stale removal: %v", err)
	}
	if rows := outboxRows(t, r.pool); rows != 0 {
		t.Fatalf("outbox retains %d rows, want the stale removal finished", rows)
	}
	if got, err := os.ReadFile(marker); err != nil || string(got) != "new work" {
		t.Fatalf("workspace provisioned while the old removal waited = %q (%v), want the new work left intact", got, err)
	}
}

func TestSourceTreeCloseWaitsForRetroOfMovedMember(t *testing.T) {
	t.Parallel()
	source, moved := retroRunningTree(), retroClosedChild()
	past := time.Now().Add(-time.Minute)
	source.Phase, source.Status, source.LingerUntil = phase.Done, "done", &past
	destination := retroRunningTree()
	destination.Key, destination.Tree = "LEGION-210", "LEGION-210"
	destination.Phase, destination.Status, destination.LingerUntil = phase.Done, "done", &past
	moved.Parent = record.ParentOf(destination.Key)
	r := newRetroOutboxRig(t, []record.Issue{source, moved, destination})
	putTakeoverTestManager(t, r.pool, r.records, moved.Key, record.Manager{
		Tree: destination.Key, ManagedAway: true, Operation: uuid.NewString(),
	})
	// The retro owes a start in the old environment, but has no live claim yet.
	run := r.openRetroAfterClose(moved, mustClaimToken(t, moved.Key, claim.RoleImplementer))
	row := mustOutboxRow(t, source.Key, record.SuperviseRequest{
		Op: "tree_close", Tree: source.Key, Role: claim.RoleArchitect, Generation: source.Generation, Linger: source.Generation,
	}, past)
	row.ID = 74
	if err := r.runner.execute(r.ctx, row); !errors.Is(err, store.ErrTakenOverEnvironment) {
		t.Fatalf("source close while the moved member owes a retro = %v, want a retry", err)
	}
	r.assertTakeoverSourceClose(source.Key, 0, false)
	r.endRetroAfterClose(moved, run, record.RetroOutcomePassed, record.RetroEndReport)
	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("retry the source close after the moved member's retro: %v", err)
	}
	r.assertTakeoverSourceClose(source.Key, 0, true)
}

func TestTakeoverJoinKeepsAnOpenRetroInItsPhysicalTree(t *testing.T) {
	t.Parallel()
	source, moved := retroRunningTree(), retroClosedChild()
	destination := retroRunningTree()
	destination.Key, destination.Tree = "LEGION-210", "LEGION-210"
	moved.Parent = record.ParentOf(destination.Key)
	r := newRetroOutboxRig(t, []record.Issue{source, moved, destination})
	openTree(t, r.pool, destination.Project, destination.Key)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordUnjoinedTakeover(ctx, tx, r.records, moved, destination.Key)
	}); err != nil {
		t.Fatalf("record the takeover of the unjoined member: %v", err)
	}
	// The retro has an environment lease and a queued start even before its worker runs.
	run := r.openRetroAfterClose(moved, mustClaimToken(t, moved.Key, claim.RoleImplementer))
	enqueueOutbox(t, r.pool, r.records, retroStart(t, moved, claim.RoleImplementer, run, 0))
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	join := func() error {
		return store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return engine.JoinAfterTakeover(ctx, tx, []string{moved.Key}, nil)
		})
	}
	if err := join(); err != nil {
		t.Fatalf("attempt to join with a retro still open: %v", err)
	}
	var target string
	if err := r.pool.QueryRow(r.ctx, `select payload->>'tree' from outbox
		where issue = $1 and kind = 'supervise' and (payload->>'retroRun')::bigint = $2`, moved.Key, run).Scan(&target); err != nil || target != source.Key {
		t.Fatalf("open retro's queued start targets %s (%v), want its recorded physical tree %s", target, err, source.Key)
	}
	r.assertTakeoverEnvironment(moved, destination.Key)
	oldClaim, _ := r.claimOf(moved, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByDaemon)

	if _, err := r.pool.Exec(r.ctx, `update run_retros set bound_at = opened_at where issue = $1 and generation = $2`, moved.Key, run); err != nil {
		t.Fatalf("make the saved retro's bound due: %v", err)
	}
	if _, err := intake.ApplyFact(r.ctx, r.pool, "outbox", "retro-bound-for-unjoined-member",
		intake.RetroBoundEnded{Issue: moved.Key, Generation: run}, engine); err != nil {
		t.Fatalf("end the saved retro through its bound: %v", err)
	}
	if got := readIssue(t, r.pool, moved.Key); got == nil || got.Tree != destination.Key || got.Generation != moved.Generation || got.ManagedAway {
		t.Fatalf("issue after its old retro ended = %+v, want joined to %s at generation %d", got, destination.Key, moved.Generation)
	}
	var closeRows int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'issue_close' and payload->>'tree' = $2`, moved.Key, source.Key).Scan(&closeRows); err != nil || closeRows != 1 {
		t.Fatalf("old retro queued %d closes of its physical claim (%v), want one", closeRows, err)
	}
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("drain the physical retro close: %v", err)
	}
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'issue_close' and payload->>'tree' = $2`, moved.Key, source.Key).Scan(&closeRows); err != nil || closeRows != 0 {
		t.Fatalf("old retro still has %d physical close rows (%v), want them finished after the join", closeRows, err)
	}
	if claim := oldClaim.Claim(); claim.Tree != source.Key || claim.State != supervise.StateRetired {
		t.Fatalf("old retro claim in %s is %s, want it retired in %s", claim.Tree, claim.State, source.Key)
	}
}

func TestFormerRootTakeoverKeepsOmittedLifecycleMembers(t *testing.T) {
	t.Parallel()
	for _, tc := range []omittedTakeoverMember{
		{name: "omitted terminal member in the old environment"},
		{name: "omitted active member in another environment", incoming: true},
		{name: "omitted member waits for its last claim to retire", incoming: true, liveClaim: true},
		{name: "stale workspace removal after a newer physical epoch", reopened: true},
	} {
		t.Run(tc.name, func(t *testing.T) { testFormerRootTakeoverWithOmittedMember(t, tc) })
	}
}

type omittedTakeoverMember struct {
	name                          string
	incoming, liveClaim, reopened bool
}

func testFormerRootTakeoverWithOmittedMember(t *testing.T, tc omittedTakeoverMember) {
	t.Helper()
	source, omitted := retroRunningTree(), retroClosedChild()
	source.Phase, source.Status = phase.Admitted, "todo"
	destination := retroRunningTree()
	destination.Key, destination.Tree = "LEGION-210", "LEGION-210"
	other := retroRunningTree()
	other.Key, other.Tree = "LEGION-211", "LEGION-211"
	if tc.incoming {
		omitted.Tree, omitted.Phase, omitted.Status = other.Key, phase.Admitted, "todo"
	}
	r := newRetroOutboxRig(t, []record.Issue{source, omitted, destination})
	openTree(t, r.pool, destination.Project, destination.Key)
	if tc.incoming {
		putOutboxIssue(t, r.pool, r.records, other)
		openTree(t, r.pool, other.Project, other.Key)
		putTakeoverTestManager(t, r.pool, r.records, omitted.Key, record.Manager{
			Tree: source.Key, ManagedAway: true, Operation: uuid.NewString(),
		})
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordTakeoverTest(ctx, tx, r.records, destination.Key, false, source)
	}); err != nil {
		t.Fatalf("record the kept-parent takeover of the old root alone: %v", err)
	}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, engine, 2, "LEGION", quietLogger())
	var worker *supervise.Machine
	if tc.liveClaim {
		worker, _ = r.claimOf(omitted, claim.RoleTester, supervise.StateSuspended, supervise.SuspendedByDaemon)
		r.runner.handlers = append(r.runner.handlers, engine, admission)
	}
	join := func(key string) {
		t.Helper()
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return engine.JoinAfterTakeover(ctx, tx, []string{key}, nil)
		}); err != nil {
			t.Fatalf("settle pending joins for %s: %v", key, err)
		}
	}
	join(source.Key)
	if tc.incoming {
		root := readIssue(t, r.pool, source.Key)
		if root == nil || root.Tree != source.Key || root.LifecycleTree() != source.Key {
			t.Fatalf("former root joined while the omitted issue still used its lifecycle: %+v", root)
		}
		r.assertTakeoverSourceClose(source.Key, 0, false)
		fact := intake.DispatchIssue{Key: omitted.Key, Seq: 2, Type: "issue.updated", ResolvedRepo: omitted.GitHubRepo,
			Title: omitted.Title, Rank: omitted.Rank, Parent: source.Key, Status: "done"}
		if _, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", "omitted-member-done", fact, engine, admission); err != nil {
			t.Fatalf("close the omitted member without ending a run: %v", err)
		}
		if closed := readIssue(t, r.pool, omitted.Key); closed == nil || closed.Phase != phase.Done || closed.Status != record.DoneStatus {
			t.Fatalf("omitted member after Dispatch close = %+v, want done phase and status", closed)
		}
		if worker != nil {
			if got := readIssue(t, r.pool, source.Key); got == nil || got.Tree != source.Key {
				t.Fatalf("former root joined before the omitted member's claim retired: %+v", got)
			}
			if err := r.runner.RunOnce(r.ctx); err != nil {
				t.Fatalf("run the omitted member's claim close: %v", err)
			}
			if got := worker.Claim().State; got != supervise.StateRetired {
				t.Fatalf("omitted member's claim = %s after close, want retired", got)
			}
		}
	}
	if got := readIssue(t, r.pool, source.Key); got == nil || got.Tree != destination.Key || got.Generation != source.Generation {
		t.Fatalf("former root = %+v, want joined to %s at generation %d", got, destination.Key, source.Generation)
	}
	if got := readIssue(t, r.pool, omitted.Key); got == nil || got.Tree != omitted.Tree ||
		got.LifecycleTree() != source.Key || got.Generation != omitted.Generation {
		t.Fatalf("omitted issue = %+v, want the same environment %s, lifecycle %s and generation %d",
			got, omitted.Tree, source.Key, omitted.Generation)
	}
	r.assertTakeoverSourceClose(source.Key, 0, true)
	if !tc.incoming {
		home, err := r.st.IssueSandboxHome(r.ctx, "legion", omitted.Key)
		if err != nil || home != "" {
			t.Fatalf("orphan sweep finds home %q (%v), want no home in the superseded environment", home, err)
		}
	}
	var retiredEpoch uint64
	if err := r.pool.QueryRow(r.ctx, `select (payload->>'retiredEpoch')::bigint from outbox
		where issue = $1 and kind = 'workspace_remove'`, omitted.Key).Scan(&retiredEpoch); err != nil || retiredEpoch == 0 {
		t.Fatalf("omitted member's workspace removal names retired epoch %d (%v), want the old epoch", retiredEpoch, err)
	}
	wantRemoved := 1
	if tc.reopened {
		later, reopened, err := r.st.ReopenTreeForRetro(r.ctx, "legion", source.Key)
		if err != nil || !reopened || later.Epoch <= retiredEpoch {
			t.Fatalf("reopen the old tree for a retro: epoch %d, reopened %t (%v)", later.Epoch, reopened, err)
		}
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			return treelifecycle.SupersedeUnstarted(ctx, tx, "legion", source.Key)
		}); err != nil {
			t.Fatalf("finish the newer physical epoch: %v", err)
		}
		wantRemoved = 0
	}

	repo, err := omitted.Repository()
	if err != nil {
		t.Fatal(err)
	}
	working, err := workspace.Location(r.runner.stateDir, repo, omitted.Key)
	if err != nil {
		t.Fatal(err)
	}
	removed := 0
	r.runner.acts = outboxActs{remove: func(_ context.Context, loc workspace.Workspace, _ sync.Locker) error {
		if loc.Dir == working.Dir {
			removed++
		}
		return nil
	}}
	if err := r.runner.RunOnce(r.ctx); err != nil {
		t.Fatalf("run the old workspace removal: %v", err)
	}
	if removed != wantRemoved {
		t.Fatalf("omitted member had %d workspace removals, want %d", removed, wantRemoved)
	}
	var remaining int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from outbox where issue = $1 and kind = 'workspace_remove'`,
		omitted.Key).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("omitted member still has %d workspace removal rows (%v), want none", remaining, err)
	}
}

func TestTakeoverDestinationReopenJoinsBeforeStartingMemberOfCleanedTree(t *testing.T) {
	t.Parallel()
	t.Run("only the cleaned source", func(t *testing.T) {
		testTakeoverDestinationReopen(t, false)
	})
	t.Run("another source still has its run", func(t *testing.T) {
		testTakeoverDestinationReopen(t, true)
	})
}

func testTakeoverDestinationReopen(t *testing.T, mixed bool) {
	t.Helper()
	source, moved := retroRunningTree(), retroClosedChild()
	past := time.Now().Add(-time.Minute)
	source.Phase, source.Status, source.LingerUntil = phase.Done, "done", &past
	destination := retroRunningTree()
	destination.Key, destination.Tree = "LEGION-210", "LEGION-210"
	destination.Generation, destination.ReadmittedGeneration = 2, 2
	destination.Phase, destination.Status = phase.Admitted, "todo"
	destination.HandedOver = true
	moved.Phase, moved.Status, moved.Parent = phase.Testing, "testing", record.ParentOf(destination.Key)
	r := newRetroOutboxRig(t, []record.Issue{source, moved, destination})
	openTree(t, r.pool, destination.Project, destination.Key)
	var otherMembers []record.Issue
	var otherRun record.StepRef
	if mixed {
		otherRoot, other := retroRunningTree(), moved
		otherRoot.Key, otherRoot.Tree = "LEGION-211", "LEGION-211"
		other.Key, other.Tree = "LEGION-212", otherRoot.Key
		putOutboxIssue(t, r.pool, r.records, otherRoot)
		putOutboxIssue(t, r.pool, r.records, other)
		openTree(t, r.pool, otherRoot.Project, otherRoot.Key)
		runs, err := store.ReadOnly(r.ctx, r.pool, "read the other source's attempt", func(ctx context.Context, tx pgx.Tx) ([]record.Run, error) {
			return r.records.OpenRuns(ctx, tx, []string{other.Key})
		})
		if err != nil || len(runs) != 1 {
			t.Fatalf("the other source's open attempts = %+v (%v), want one", runs, err)
		}
		otherRun = runs[0].Ref
		otherMembers = append(otherMembers, other)
	}

	// Seed the result of the old tree's cleanup without depending on its takeover wait rule.
	lifecycle, reserved, err := r.st.ReserveWorkflowTreeCleanup(r.ctx, "legion", source.Key, source.Generation)
	if err != nil || !reserved {
		t.Fatalf("seed the source cleanup: reserved %t, %v", reserved, err)
	}
	if err := r.st.CleanupReservedTree(r.ctx, "legion", source.Key, lifecycle.Epoch, r.rt); err != nil {
		t.Fatalf("confirm the source cleanup: %v", err)
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordUnjoinedTakeover(ctx, tx, r.records, moved, destination.Key, otherMembers...); err != nil {
			return err
		}
		if err := endTakeoverTestRuns(ctx, tx, r.records, moved.Key); err != nil {
			return err
		}
		if err := r.records.OweMembers(ctx, tx, destination.Key); err != nil {
			return err
		}
		return r.records.PutGate(ctx, tx, record.DesignGate{
			Issue: destination.Key, ArtifactID: "reopened-spec", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true,
		})
	}); err != nil {
		t.Fatalf("seed the receiving tree's owed member return: %v", err)
	}

	engine := workflow.New(r.records, workflow.Config{
		Project: "LEGION", Repositories: testRepositories, Steps: []record.DesignStep{record.DesignStepSpec},
	}, quietLogger(), workflowtest.Core)
	admission := admit.New(r.records, engine, 2, "LEGION", quietLogger())
	if _, err := intake.ApplyFact(r.ctx, r.pool, "test", "reopened-destination", intake.ControllerTick{}, engine, admission); err != nil {
		t.Fatalf("run the return of the moved member: %v", err)
	}
	if root := readIssue(t, r.pool, destination.Key); root == nil || root.MembersOwed {
		t.Fatalf("receiving root after admission pass = %+v, want the member return paid", root)
	}
	got := readIssue(t, r.pool, moved.Key)
	if got == nil || got.Tree != destination.Key || got.Generation != moved.Generation || got.ManagedAway {
		t.Fatalf("moved issue after readmission = %+v, want joined to %s at generation %d", got, destination.Key, moved.Generation)
	}
	var target string
	var generation uint64
	if err := r.pool.QueryRow(r.ctx, `select payload->>'tree', (payload->>'generation')::bigint
		from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'tester'
		order by id limit 1`, moved.Key).Scan(&target, &generation); err != nil || target != destination.Key || generation != moved.Generation {
		t.Fatalf("returned tester start = %s at generation %d (%v), want %s at generation %d",
			target, generation, err, destination.Key, moved.Generation)
	}
	for _, other := range otherMembers {
		r.assertTakeoverEnvironment(other, destination.Key)
		runs, err := store.ReadOnly(r.ctx, r.pool, "read the other source's returned attempt", func(ctx context.Context, tx pgx.Tx) ([]record.Run, error) {
			return r.records.OpenRuns(ctx, tx, []string{other.Key})
		})
		if err != nil || len(runs) != 1 || runs[0].Ref != otherRun {
			t.Fatalf("the other source's attempt changed to %+v (%v), want the same open run %+v", runs, err, otherRun)
		}
	}
}

func recordUnjoinedTakeover(ctx context.Context, tx pgx.Tx, records record.Store, moved record.Issue, destination string, other ...record.Issue) error {
	return recordTakeoverTest(ctx, tx, records, destination, true, append([]record.Issue{moved}, other...)...)
}

func recordTakeoverTest(ctx context.Context, tx pgx.Tx, records record.Store, destination string, managedAway bool, members ...record.Issue) error {
	keys := make([]string, 0, len(members))
	for _, member := range members {
		keys = append(keys, member.Key)
	}
	take := record.TakeIn{Operation: uuid.NewString(), Issue: keys[0], Tree: destination,
		State: record.TakeInPending, Kind: record.TakeInKindTakeover, Issues: keys}
	if managedAway {
		take.Parent = destination
	}
	if err := records.PutTakeIn(ctx, tx, take); err != nil {
		return err
	}
	generations := make(map[string]uint64, len(members))
	for _, member := range members {
		if err := records.PutIssueManager(ctx, tx, member.Key, record.Manager{
			Tree: destination, Operation: take.Operation, ManagedAway: managedAway,
		}); err != nil {
			return err
		}
		generations[member.Key] = member.Generation
	}
	take.State = record.TakeInTaken
	return records.SettleTakeIn(ctx, tx, take, generations)
}

func endTakeoverTestRuns(ctx context.Context, tx pgx.Tx, records record.Store, issue string) error {
	runs, err := records.OpenRuns(ctx, tx, []string{issue})
	if err != nil {
		return err
	}
	for _, run := range runs {
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
	}
	return nil
}

func (r *retroOutboxRig) assertTakeoverEnvironment(issue record.Issue, managing string) {
	r.t.Helper()
	got := readIssue(r.t, r.pool, issue.Key)
	if got == nil || got.Tree != issue.Tree || got.ManagingTree() != managing || !got.ManagedAway || got.Generation != issue.Generation {
		r.t.Fatalf("issue after deferred join = %+v, want environment %s and management %s at generation %d",
			got, issue.Tree, managing, issue.Generation)
	}
}

func (r *retroOutboxRig) assertTakeoverSourceClose(source string, wantRows int, wantCleaned bool) {
	r.t.Helper()
	var started, confirmed bool
	if err := r.pool.QueryRow(r.ctx, `select cleanup_started, cleanup_confirmed_at is not null
		from tree_lifecycles where project = 'legion' and tree = $1`, source).Scan(&started, &confirmed); err != nil {
		r.t.Fatalf("read source tree lifecycle: %v", err)
	}
	var rows, waiting int
	var lastError string
	if err := r.pool.QueryRow(r.ctx, `select count(*), count(*) filter (where last_error like '%' || $2 || '%'),
		coalesce(max(last_error), '') from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'tree_close'`,
		source, store.ErrTakenOverEnvironment.Error()).Scan(&rows, &waiting, &lastError); err != nil {
		r.t.Fatalf("read source tree close rows: %v", err)
	}
	if rows != wantRows || waiting != wantRows || started != wantCleaned || confirmed != wantCleaned {
		r.t.Fatalf("%s close rows=%d (%d waiting, last error %q), cleanup started=%t confirmed=%t; want %d waiting rows, started=%t confirmed=%t",
			source, rows, waiting, lastError, started, confirmed, wantRows, wantCleaned, wantCleaned)
	}
}
