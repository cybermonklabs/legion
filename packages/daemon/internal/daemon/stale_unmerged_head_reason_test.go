package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAHeadItsOwnOpenPullRequestHoldsIsNoUnmergedReason is BET-2480's and INFRA-9633's order: the
// task passes at a head, its pull request waits in the merge queue, and a counted read runs while it
// waits. The head is not work no merge holds, it is work on its way in, so the read names it no
// unmerged head. When that pull request ends without a merge the next read names it again.
func TestAHeadItsOwnOpenPullRequestHoldsIsNoUnmergedReason(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	base := repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if !repo.Handler(w, req) {
			githubtest.Unexpected(t, w, req)
		}
	}})
	for _, tc := range []struct {
		name  string
		state record.PullRequestState
		named bool
	}{
		{name: "while its pull request is open", state: record.PullRequestOpen},
		{name: "once that pull request closes unmerged", state: record.PullRequestClosed, named: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			since := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
			issue := waitingIssue(t, since, record.StoredWait{Entered: since})
			putOutboxIssue(t, pool, records, issue)
			version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
				Source: record.PlanSourceOwner, GivenAt: since}
			tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "t", PlanVersion: 1,
				BlockText: "Task t.", State: record.TaskWaiting}}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "t", passed); err != nil {
					return err
				}
				// Another pull of the issue merged, so the read has a merged head to compare against.
				if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: 12, Head: base, SHA: base,
					Base: "main", Repo: issue.Repo, MergedAt: since}); err != nil {
					return err
				}
				// The task's own pull request holds the passed head and has not merged.
				return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 13,
					Branch: claim.IssueBranch(issue.Key), Base: "main", HeadSHA: passed, State: tc.state, Failing: []string{}})
			}); err != nil {
				t.Fatalf("store the plan and pull requests of %s: %v", issue.Key, err)
			}
			handler := &outboxFactHandler{}
			runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
				handlers: []intake.Handler{handler}, now: func() time.Time { return since.Add(time.Hour) }}
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, since.Add(time.Hour))
			if err := runner.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			named := slices.ContainsFunc(capturedUnmergedHeads(t, handler), func(head unmergedHeadEvidence) bool {
				return head.Head == passed
			})
			if named != tc.named {
				t.Fatalf("the read named %s as unmerged = %t, want %t: %+v", passed, named, tc.named, capturedUnmergedHeads(t, handler))
			}
		})
	}
}

// TestACountedReadEndsALiveReasonItFindsHeld is the other half of the order: the reason is already
// recorded, no change carries it, and nothing re-tested it after the merge. The read's own
// comparison ends it, with no further merge and no person's write. A merged head that does not hold
// it leaves it standing.
func TestACountedReadEndsALiveReasonItFindsHeld(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	holding := repo.Commit(t, "task", map[string]string{"more": "after the task\n"}, "A head that holds the task's work")
	missing := repo.Commit(t, "other", map[string]string{"other": "elsewhere\n"}, "A head that does not")
	for _, tc := range []struct {
		name       string
		mergedHead string
		ends       bool
	}{
		{name: "a merged head that holds it ends it", mergedHead: holding, ends: true},
		{name: "a merged head that does not hold it leaves it standing", mergedHead: missing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The counter is this case's own: the subtests run together and share nothing.
			compares := &comparedPairs{}
			api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
				compares.saw(req.URL.Path)
				if !repo.Handler(w, req) {
					githubtest.Unexpected(t, w, req)
				}
			}})
			ctx := context.Background()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			since := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
			now := since.Add(time.Hour)
			issue := waitingIssue(t, since, record.StoredWait{Entered: since})
			putOutboxIssue(t, pool, records, issue)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				// A reason recorded outside any change: no carried_by and no merged_at, which the
				// carried-only read never compared.
				if _, err := records.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation,
					Kind: record.DefectKindUnmergedHead, Head: passed, UnmergedTask: "t",
					Text: "task t passed at " + passed + ", which no merged head holds", ReportedAt: since}); err != nil {
					return err
				}
				_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: 12, Head: tc.mergedHead,
					SHA: tc.mergedHead, Base: "main", Repo: issue.Repo, MergedAt: now})
				return err
			}); err != nil {
				t.Fatalf("store the reason and the merge of %s: %v", issue.Key, err)
			}
			handler := &outboxFactHandler{}
			runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
				handlers: []intake.Handler{handler}, now: func() time.Time { return now }}
			before := compares.count()
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
			if err := runner.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			named := slices.ContainsFunc(capturedUnmergedHeads(t, handler), func(head unmergedHeadEvidence) bool {
				return head.Head == passed
			})
			if named == tc.ends {
				t.Fatalf("the read named %s as unmerged = %t, want %t", passed, named, !tc.ends)
			}
			// The GitHub cost of reading every live reason instead of the carried ones: at most one
			// comparison per (live reason, merged head) pair, inside the read that already runs. One
			// live reason and one merged head bound it at one pair, however many requests one
			// comparison takes.
			if spent := compares.count() - before; spent > 1 {
				t.Fatalf("the read compared %d distinct pairs for one live reason and one merged head, want at most one", spent)
			}
			applyRead(t, ctx, pool, records, issue, handler, now)
			if live := openUnmergedReasons(t, ctx, pool, issue.Key, passed); (live == 0) != tc.ends {
				t.Fatalf("after the read %s has %d live reasons, ends = %t", passed, live, tc.ends)
			}
			if proved, reason := endedReason(t, ctx, pool, issue.Key, passed); proved != tc.ends ||
				(tc.ends && reason != record.DefectHeadMerged) {
				t.Fatalf("after the read %s is proved = %t with withdraw reason %q; want proved = %t ending as %q",
					passed, proved, reason, tc.ends, record.DefectHeadMerged)
			}
			// The reason the read answered opens no change, and the one it did not answer still does.
			after := storedIssueOf(t, ctx, pool, records, issue.Key)
			if opened := after.NextChange != 0; opened == tc.ends {
				t.Fatalf("after the read %s stands at generation %d with change %d; want %s",
					issue.Key, after.Generation, after.NextChange, map[bool]string{true: "no open change", false: "an open change"}[tc.ends])
			}
		})
	}
}

// applyRead takes the read's own answer through the engine, which is what ends a reason the read
// found held and what decides the next change's reasons.
func applyRead(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue,
	handler *outboxFactHandler, now time.Time,
) {
	t.Helper()
	facts := handler.facts()
	if len(facts) != 1 {
		t.Fatalf("the read carried %#v, want one fact", facts)
	}
	clock := func() time.Time { return now }
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Clock: clock}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, issue.Project, quietLogger())
	admission.UseClock(clock)
	stored := storedIssueOf(t, ctx, pool, records, issue.Key)
	if stored.Phase != phase.Verifying {
		stored.Phase, stored.Status, stored.DispatchStatus = phase.Verifying, "testing", "testing"
		putOutboxIssue(t, pool, records, *stored)
	}
	applyFact(t, pool, "github", "close-read", facts[0], engine, admission)
}

// openUnmergedReasons counts the reasons for the head that are open to the close gate, which is the
// predicate record.OpenDefects reads and CloseWaitOf then counts: a proof timestamp alone would say
// a reason had ended while the close still waited for it.
func openUnmergedReasons(t *testing.T, ctx context.Context, pool *store.Pool, issue, head string) int {
	t.Helper()
	var open int
	if err := pool.QueryRow(ctx, `select count(*) from defects
		where issue = $1 and kind = 'unmerged_head' and head = $2
		  and withdrawn_at is null and merged_at is null`, issue, head).Scan(&open); err != nil {
		t.Fatal(err)
	}
	return open
}

func endedReason(t *testing.T, ctx context.Context, pool *store.Pool, issue, head string) (bool, string) {
	t.Helper()
	var proved bool
	var reason string
	if err := pool.QueryRow(ctx, `select unmerged_head_proved_at is not null, coalesce(withdraw_reason, '')
		from defects where issue = $1 and kind = 'unmerged_head' and head = $2`, issue, head).Scan(&proved, &reason); err != nil {
		t.Fatal(err)
	}
	return proved, reason
}

// comparedPairs counts the distinct base...head comparisons a read asks GitHub for. One comparison
// can take more than one request, so the pair is what bounds the cost, not the request count.
type comparedPairs struct {
	mu    sync.Mutex
	pairs map[string]bool
}

func (c *comparedPairs) saw(path string) {
	at := strings.Index(path, "/compare/")
	if at < 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pairs == nil {
		c.pairs = map[string]bool{}
	}
	c.pairs[path[at+len("/compare/"):]] = true
}

func (c *comparedPairs) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pairs)
}
