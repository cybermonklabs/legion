package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start the workflow core owed (record.SuperviseRequest.OwedEffect) tells the core the outbox is
// done with it (owedRowDropped) once at each drop. The seven validator drops are an earlier
// generation, a step that no longer stands, an entry its role has left (superviseFences), an issue
// out of the workflow, a stopped task's role,
// a lingering tree (workflowStartStale) and a stale wait-time (staleStart). Where the core refuses
// the call, the row is not dropped: the run fails with that refusal, no executor runs, no drop is
// logged and the row stays queued for its retry, as main's executor returned the error.
func TestAStaleStartTheCoreOwedTellsTheCoreOnceAndRetriesItsRefusal(t *testing.T) {
	t.Parallel()
	const owed = 107
	for _, tc := range []struct {
		name string
		why  string
		rig  func(t *testing.T) (*outbox, *store.Pool, string, record.SuperviseRequest)
	}{
		{"an earlier generation", "it serves generation 1, and the issue is at 2", func(t *testing.T) (*outbox, *store.Pool, string, record.SuperviseRequest) {
			issue := startIssue(phase.Implementing, "in_progress")
			issue.Generation = 2
			runner, pool, _ := startRunner(t, issue)
			return runner, pool, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1,
				Phase: phase.Implementing, Task: "Implement it"}
		}},
		{"a step that no longer stands", "the step its start serves no longer stands", func(t *testing.T) (*outbox, *store.Pool, string, record.SuperviseRequest) {
			issue := startIssue(phase.Testing, "testing")
			runner, pool, _ := startRunner(t, issue)
			return runner, pool, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1,
				Phase: phase.Implementing, Task: "Implement it"}
		}},
		{"an entry its role has left", "a later entry of its role superseded it", func(t *testing.T) (*outbox, *store.Pool, string, record.SuperviseRequest) {
			issue := startIssue(phase.Implementing, "in_progress")
			runner, pool, _ := startRunner(t, issue)
			run := seedEntryRun(t, pool, issue.Key, claim.RoleImplementer, record.RunEntry{Entry: 2, Task: "Implement it again."}, time.Now())
			return runner, pool, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1,
				Phase: phase.Implementing, Task: "Implement it", Entry: 1, PlanTask: run.Ref.Task().String(), Claim: run.Claim}
		}},
		{"an issue out of the workflow", "its issue has left the workflow", func(t *testing.T) (*outbox, *store.Pool, string, record.SuperviseRequest) {
			issue := startIssue(phase.Implementing, "done")
			runner, pool, _ := startRunner(t, issue)
			return runner, pool, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
				Generation: issue.Generation, Task: "Continue."}
		}},
		{"a stopped task's role", "it starts the role of a stopped task's step", func(t *testing.T) (*outbox, *store.Pool, string, record.SuperviseRequest) {
			issue := startIssue(phase.Held, "testing")
			issue.Hold = &record.Hold{From: phase.Testing, Reason: record.HoldTaskStopped}
			runner, pool, _ := startRunner(t, issue)
			return runner, pool, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
				Generation: issue.Generation, Task: "Test it."}
		}},
		{"a lingering tree", "its tree lingers", func(t *testing.T) (*outbox, *store.Pool, string, record.SuperviseRequest) {
			root := checkRoot()
			parent := root.Key
			child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: root.Key, Parent: &parent, Title: "child", Phase: phase.Testing, Generation: 1, Status: "testing", Rank: "V"}
			runner, pool, _ := startRunner(t, root, child)
			return runner, pool, child.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleTester, Generation: 1,
				Phase: phase.Testing, Task: "Carry on testing."}
		}},
		{"a stale wait-time", "its wait time is stale", func(t *testing.T) (*outbox, *store.Pool, string, record.SuperviseRequest) {
			issue := startIssue(phase.Implementing, "in_progress")
			runner, pool, _ := startRunner(t, issue)
			return runner, pool, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
				Generation: issue.Generation, WaitID: "wait-1", Task: "Your wait is over."}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, pool, issue, start := tc.rig(t)
			start.OwedEffect = owed
			var mu sync.Mutex
			var told []string
			runner.owedDelivered = func(_ context.Context, key string, id core.EffectID, _ time.Time) error {
				mu.Lock()
				defer mu.Unlock()
				told = append(told, fmt.Sprintf("%s/%d", key, id))
				if id != owed || key != issue {
					t.Errorf("the core was told of effect %d of %s, want effect %d of %s", id, key, owed, issue)
				}
				return nil
			}
			runner.coreNow = time.Now
			var s staleRun
			s.watch(runner)
			row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue, start, time.Now()))
			s.run(t, runner, pool, row, tc.why)
			mu.Lock()
			got := append([]string(nil), told...)
			mu.Unlock()
			if len(got) != 1 {
				t.Fatalf("the core was told %d times of the dropped start it owed (%q), want once", len(got), got)
			}
		})
		t.Run(tc.name+", the core refusing", func(t *testing.T) {
			t.Parallel()
			runner, pool, issue, start := tc.rig(t)
			start.OwedEffect = owed
			refused := errors.New("the core is down")
			runner.owedDelivered = func(context.Context, string, core.EffectID, time.Time) error { return refused }
			runner.coreNow = time.Now
			var s staleRun
			s.watch(runner)
			row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue, start, time.Now()))
			ctx := context.Background()
			err := runner.execute(ctx, row)
			runner.settle(ctx, row, err)
			if !errors.Is(err, refused) {
				t.Fatalf("the run = %v, want the core's refusal", err)
			}
			s.mu.Lock()
			executed := len(s.executed)
			s.mu.Unlock()
			if executed != 0 {
				t.Fatalf("the executor ran %d times, want none", executed)
			}
			if strings.Contains(s.logs.String(), `msg="outbox row dropped by its validator"`) {
				t.Fatalf("the row was logged dropped though the core refused: %s", s.logs.String())
			}
			var left int
			if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", row.ID).Scan(&left); err != nil || left != 1 {
				t.Fatalf("outbox row %d left %d times (read error %v), want it queued for its retry", row.ID, left, err)
			}
		})
	}
	// End the issue while the executor creates the claim. The stale start must still tell the
	// core, but it must not launch the queued claim.
	for _, refused := range []bool{false, true} {
		name := "an issue that leaves while the executor creates its claim"
		var want error
		if refused {
			name += ", the core refusing"
			want = errors.New("the core is down")
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			issue := startIssue(phase.Implementing, "in_progress")
			runner, pool, sup := startRunner(t, issue)
			claims := sup.deps.Store.(*outboxClaimStore)
			claims.afterPut(func(c supervise.Claim) {
				if c.State == supervise.StateQueued {
					left := issue
					left.Status = "done"
					putOutboxIssue(t, pool, runner.records, left)
					claims.afterPut(nil)
				}
			})
			var told int
			runner.coreNow = time.Now
			runner.owedDelivered = func(_ context.Context, key string, id core.EffectID, _ time.Time) error {
				told++
				if key != issue.Key || id != owed {
					t.Errorf("the core was told of effect %d of %s, want effect %d of %s", id, key, owed, issue.Key)
				}
				return want
			}
			var s staleRun
			s.watch(runner)
			row := leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
				Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: issue.Generation, Task: "Implement it", OwedEffect: owed,
			}, time.Now()))
			ctx := t.Context()
			err := runner.execute(ctx, row)
			runner.settle(ctx, row, err)
			if !errors.Is(err, want) {
				t.Fatalf("the run = %v, want the core's answer %v", err, want)
			}
			if told != 1 {
				t.Fatalf("the core was told %d times of the start dropped after claim creation, want once", told)
			}
			token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			held, found, err := claims.ReadClaim(ctx, token)
			if err != nil || !found || held.State != supervise.StateQueued || held.Locator != nil {
				t.Fatalf("claim after the attempt: found=%t state=%s locator=%+v err=%v, want queued without a process", found, held.State, held.Locator, err)
			}
			var queued bool
			if err := pool.QueryRow(ctx, "select exists (select 1 from outbox where id = $1)", row.ID).Scan(&queued); err != nil || queued != refused {
				t.Fatalf("row still queued = %v (read error %v), want %v", queued, err, refused)
			}
		})
	}
}
