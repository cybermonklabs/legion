package daemon

import (
	"context"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A task's own pull request that the record holds closed and not merged counts for the close only
// once GitHub has shown its state in this read. A reopen whose webhook is late holds the issue at
// the head GitHub shows, which is not on the default branch. A read GitHub refuses or does not
// answer fails the read, so the outbox reads again, rather than counting the record, and the next
// read that GitHub answers sees the reopen. A pull request GitHub shows still closed lets the issue
// finish.
//
// One the record holds open counts as it did: a read of it that GitHub does not answer leaves no
// proof of its head, and the read itself counts, so the open head holds the issue.
func TestCloseReadUsesTheLiveStateOfEachTaskPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded record.PullRequestState
		state    string
		refusals int
		limited  bool
		failed   bool
		want     phase.Phase
	}{
		{name: "recorded_closed_still_closed", recorded: record.PullRequestClosed, state: "closed", want: phase.Done},
		{name: "recorded_closed_reopened", recorded: record.PullRequestClosed, state: "open", want: phase.Verifying},
		{name: "recorded_closed_reopened_read_unavailable", recorded: record.PullRequestClosed, state: "open",
			refusals: http.StatusServiceUnavailable, failed: true, want: phase.Verifying},
		{name: "recorded_closed_reopened_read_rate_limited", recorded: record.PullRequestClosed, state: "open",
			refusals: http.StatusForbidden, limited: true, failed: true, want: phase.Verifying},
		{name: "recorded_closed_reopened_read_timed_out", recorded: record.PullRequestClosed, state: "open",
			refusals: http.StatusGatewayTimeout, failed: true, want: phase.Verifying},
		{name: "recorded_open_read_unavailable", recorded: record.PullRequestOpen, state: "open",
			refusals: http.StatusServiceUnavailable, want: phase.Verifying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskBranchRig(t, plannedTask{id: "t"}, plannedTask{id: "m", needs: []string{"t"}})
			branch := rig.branch(t, "t")
			main := rig.github.Head(t, "main")
			git := fixturegit.Isolated(t, t.TempDir())
			git.Run(rig.github.Dir(), "git", "update-ref", "refs/heads/"+branch, main)
			head := rig.github.Commit(t, branch, map[string]string{"task.txt": "task work\n"}, "Task work outside main")
			readAt := time.Now().UTC().Truncate(time.Second)
			entered, recordedAt, updatedAt := readAt.Add(-3*time.Minute), readAt.Add(-2*time.Minute), readAt.Add(-time.Minute)
			issue := waitingIssue(t, entered, record.StoredWait{Entered: entered})
			issue.Generation = taskBranchIssue.Generation
			putOutboxIssue(t, rig.pool, rig.records, issue)
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := rig.records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{
					Number: 42, Head: main, SHA: main, Base: "main", Repo: issue.Repo, MergedAt: entered,
				}); err != nil {
					return err
				}
				task := storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, "t")
				if err := rig.records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
					return err
				}
				return rig.records.PutPullRequest(ctx, tx, record.PullRequest{
					Issue: issue.Key, Repo: issue.Repo, Number: 44, State: tc.recorded,
					Branch: branch, Base: "main", HeadSHA: head, HeadUpdatedAt: recordedAt, Failing: []string{},
				})
			}); err != nil {
				t.Fatalf("record the merge and the task pull request: %v", err)
			}
			// GitHub holds #44 in tc.state. It refuses or does not answer the first read where
			// tc.refusals is set, and answers every read after it.
			var refused atomic.Bool
			rig.serve(t, func(w http.ResponseWriter, req *http.Request) bool {
				if req.Method != http.MethodGet || req.URL.Path != "/repos/acme/widgets/pulls/44" {
					return false
				}
				if tc.refusals != 0 && refused.CompareAndSwap(false, true) {
					if tc.limited {
						w.Header().Set("X-RateLimit-Remaining", "0")
						w.Header().Set("Retry-After", "60")
					}
					http.Error(w, `{"message":"GitHub did not answer"}`, tc.refusals)
					return true
				}
				_, _ = fmt.Fprintf(w, `{"number":44,"state":%q,"merged":false,"updated_at":%q,"head":{"ref":%q,"sha":%q},"base":{"ref":"main","repo":{"full_name":"acme/widgets"}}}`,
					tc.state, updatedAt.Format(time.RFC3339), branch, head)
				return true
			})
			rig.runner.dispatch = &closeReadBoard{results: dispatch.IssueResults{Issue: issue.Key}}
			rig.runner.now = func() time.Time { return readAt }
			row := leasedOutboxRow(t, rig.pool, rig.records, mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, readAt))
			read := func(attempt int) error {
				t.Helper()
				row.Attempts = attempt
				if attempt > 0 {
					row.LeaseToken = leaseOutboxRow(t, rig.pool, row.ID)
				}
				return rig.runner.execute(t.Context(), row)
			}
			err := read(0)
			if (err != nil) != tc.failed {
				t.Fatalf("the close read with #44 recorded %s and GitHub answering status %d: %v, want a failure the outbox retries exactly when the state of a pull request recorded closed went unread",
					tc.recorded, tc.refusals, err)
			}
			if after := recordOf(t, rig.pool, rig.records, issue.Key); after.Phase != tc.want || (after.ClosedOnChecksAt != nil) != (tc.want == phase.Done) {
				t.Fatalf("after the close read with #44 recorded %s, %s on GitHub (first read status %d): issue is %s (closed on checks: %t), want %s",
					tc.recorded, tc.state, tc.refusals, after.Phase, after.ClosedOnChecksAt != nil, tc.want)
			}
			if !tc.failed {
				return
			}
			// The outbox reads again, and GitHub answers this time: the reopen is seen.
			if err := read(1); err != nil {
				t.Fatalf("the close read again after GitHub did not answer: %v", err)
			}
			if after := recordOf(t, rig.pool, rig.records, issue.Key); after.Phase != phase.Verifying || after.ClosedOnChecksAt != nil {
				t.Fatalf("after the close read again, issue is %s (closed on checks: %t), want verifying", after.Phase, after.ClosedOnChecksAt != nil)
			}
			var state record.PullRequestState
			if err := rig.pool.QueryRow(t.Context(), `select state from pull_requests where repo = $1 and number = 44`, issue.Repo).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state != record.PullRequestOpen {
				t.Fatalf("after the close read again the record holds #44 %s, want the reopen GitHub shows", state)
			}
		})
	}
}
