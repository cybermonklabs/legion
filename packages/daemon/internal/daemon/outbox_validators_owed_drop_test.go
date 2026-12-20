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
)

// A start the workflow core owed (record.SuperviseRequest.OwedEffect) that a validator drops as
// stale tells the core the outbox is done with it (owedRowDropped), once, at each of the seven
// drops main's executor made that call at: an earlier generation, a step that no longer stands, an
// entry its role has left (superviseFences), an issue out of the workflow, a stopped task's role,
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
}
