package daemon

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// carriedReads is a handler that keeps each stacked carry read's fact the outbox applies.
type carriedReads struct {
	mu    sync.Mutex
	facts []intake.StackedCarryReadDone
}

func (c *carriedReads) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if read, ok := fact.(intake.StackedCarryReadDone); ok {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.facts = append(c.facts, read)
	}
	return intake.Result{}, nil
}

func (c *carriedReads) applied() []intake.StackedCarryReadDone {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]intake.StackedCarryReadDone(nil), c.facts...)
}

// A stacked carry read asks GitHub's compare of the waiting merge's commit with the head of the
// pull request that may carry it, in the issue's repository, and applies the status GitHub
// answered (stackedCarryRead): the compare of a real repository behind the fake GitHub. The child
// LEGION-209 is done and its check waits on legion/LEGION-208.b, where its change stands at commit
// X. Each case:
//   - held: the head is a later commit of that branch, so it holds X: ahead.
//   - not_held: the head is a commit of main that X never reached: diverged.
//   - unknown_commit: the waiting commit is none the repository holds, so each compare answers 404;
//     the row reads again after each failed attempt and the last of mergeStateLadderReads applies
//     the failure (Unread) with no status.
//   - not_done: the issue is no longer done, so the row finishes without reading GitHub and
//     applies nothing.
//   - left_at_backlog: the issue left the workflow at the backlog, which keeps its phase at done
//     and spends its waits, so the row finishes without reading GitHub and applies nothing.
//
// The fault it catches is a read that decides the carry without GitHub's compare, one that gives
// up on a failed read without telling the engine, which would leave the wait for good, or one that
// reads GitHub for an issue whose waits a leave spent.
func TestAStackedCarryReadAppliesGitHubsCompareOfTheWaitingMerge(t *testing.T) {
	t.Parallel()
	const branch = "legion/LEGION-208.b"
	onBranch := func(t *testing.T, rig *taskBranchRig) string {
		return rig.github.Commit(t, branch, map[string]string{"z.txt": "z\n"}, "the task that merges")
	}
	for _, tc := range []struct {
		name string
		// head makes the head of the pull request that may carry the wait, after the waiting commit.
		head func(t *testing.T, rig *taskBranchRig) string
		// unknown names a waiting commit the repository does not hold.
		unknown bool
		done    bool
		// left keeps the phase at done under the status backlog, as a leave at the backlog does.
		left   bool
		status string
	}{
		{name: "held", head: onBranch, done: true, status: "ahead"},
		{name: "not_held", done: true, status: "diverged", head: func(t *testing.T, rig *taskBranchRig) string {
			return rig.github.Commit(t, "main", map[string]string{"main.txt": "main\n"}, "main moves on")
		}},
		{name: "unknown_commit", head: onBranch, unknown: true, done: true},
		{name: "not_done", head: onBranch},
		{name: "left_at_backlog", head: onBranch, left: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := &taskBranchRig{pool: isolatedOutboxPool(t), records: record.NewStore(), github: githubtest.GitRepository(t, "acme", "widgets", "main")}
			api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if !rig.github.Handler(w, r) {
					githubtest.Unexpected(t, w, r)
				}
			}})
			reads := &carriedReads{}
			rig.runner = &outbox{log: quietLogger(), pool: rig.pool, dispatchProject: "LEGION", records: rig.records, tokens: roleTokens{}, project: "legion",
				githubAPI: api, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now,
				mergeStateWait: func() time.Duration { return 0 }, handlers: []intake.Handler{reads}}
			child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
				Tree: "LEGION-208", Title: "child", Phase: phase.Done, Status: record.DoneStatus, Generation: 1, Rank: "B"}
			switch {
			case tc.left:
				child.Status = "backlog"
			case !tc.done:
				child.Phase, child.Status = phase.Merging, "retro"
			}
			putOutboxIssue(t, rig.pool, rig.records, child)
			waiting := rig.github.Commit(t, branch, map[string]string{"child.txt": "child\n"}, "the child's merge")
			if tc.unknown {
				waiting = strings.Repeat("0", 40)
			}
			head := tc.head(t, rig)
			after := time.Date(2026, 11, 29, 10, 1, 0, 0, time.UTC)
			payload := record.StackedCarryRead{Repo: "acme/widgets", Branch: "legion/LEGION-209", Base: branch, After: after, Commit: waiting, Number: 45, Head: head}
			row, err := record.NewOutboxRow(child.Key, payload, time.Now())
			if err != nil {
				t.Fatalf("make the stacked carry read row: %v", err)
			}
			var id int64
			if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				id, err = rig.records.EnqueueID(ctx, tx, row)
				return err
			}); err != nil {
				t.Fatalf("queue the stacked carry read row: %v", err)
			}
			attempts := 0
			for ; attempts < mergeStateLadderReads; attempts++ {
				if err := rig.execute(id); err == nil {
					break
				}
			}
			got := reads.applied()
			if !tc.done {
				if len(got) != 0 || attempts != 0 {
					t.Fatalf("the read of an issue not done applied %+v in %d attempts, want nothing in one", got, attempts+1)
				}
				return
			}
			if len(got) != 1 {
				t.Fatalf("the read applied %+v, want one fact", got)
			}
			fact := got[0]
			if fact.Issue != child.Key || fact.Repo != payload.Repo || fact.Branch != payload.Branch || fact.Base != branch || !fact.After.Equal(after) ||
				fact.Commit != waiting || fact.Number != 45 || fact.Head != head {
				t.Errorf("the fact = %+v, want the row's wait and commits (%+v)", fact, payload)
			}
			if tc.unknown {
				if fact.Status != "" || fact.Unread == "" || attempts != mergeStateLadderReads-1 {
					t.Errorf("the failed read applied status %q, unread %q at attempt %d, want no status and the failure at attempt %d",
						fact.Status, fact.Unread, attempts+1, mergeStateLadderReads)
				}
				return
			}
			if fact.Status != tc.status || fact.Unread != "" || attempts != 0 {
				t.Errorf("the read applied status %q, unread %q at attempt %d, want %q at the first", fact.Status, fact.Unread, attempts+1, tc.status)
			}
		})
	}
}
