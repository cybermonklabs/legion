package daemon

import (
	"context"
	"encoding/json"
	"fmt"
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
		name    string
		state   record.PullRequestState
		pending bool
	}{
		{name: "while its pull request is open", state: record.PullRequestOpen, pending: true},
		{name: "once that pull request closes unmerged", state: record.PullRequestClosed},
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
				if _, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: 12, Head: base, HeadConfirmed: true, SHA: base,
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
			// The read names a pending head in both lists: in flight for this release, and among the
			// unmerged heads for a release before this change, which reads only that field. What
			// separates the two cases is the in-flight list.
			pending := slices.ContainsFunc(capturedInFlightHeads(t, handler), func(head unmergedHeadEvidence) bool {
				return head.Head == passed
			})
			if pending != tc.pending {
				t.Fatalf("the read named %s in flight = %t, want %t", passed, pending, tc.pending)
			}
			named := slices.ContainsFunc(capturedUnmergedHeads(t, handler), func(head unmergedHeadEvidence) bool {
				return head.Head == passed
			})
			if !named {
				t.Fatalf("the read left %s out of the unmerged heads, which a release before this change reads", passed)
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
				_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: 12, Head: tc.mergedHead, HeadConfirmed: true,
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
			// The reason it ended no longer holds the close: with nothing else in the wait, the issue
			// closes on this read. The one still standing holds it.
			if closed := after.ClosedOnChecksAt != nil; closed != tc.ends {
				t.Fatalf("after the read %s has close marker %v, want closed = %t", issue.Key, after.ClosedOnChecksAt, tc.ends)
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

// openUnmergedReasons counts the reasons for the head that record.OpenDefects returns, the rows
// CloseWaitOf then counts: a proof timestamp alone would say a reason had ended while the close
// still waited for it.
func openUnmergedReasons(t *testing.T, ctx context.Context, pool *store.Pool, issue, head string) int {
	t.Helper()
	var open int
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		defects, err := record.NewStore().OpenDefects(ctx, tx, issue)
		open = 0
		for _, defect := range defects {
			if defect.Kind == record.DefectKindUnmergedHead && defect.Head == head {
				open++
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return open
}

// carriedBy answers the change that carries the reason for the head, or zero when none does.
func carriedBy(t *testing.T, ctx context.Context, pool *store.Pool, issue, head string) uint64 {
	t.Helper()
	var carried int64
	if err := pool.QueryRow(ctx, `select coalesce(carried_by, 0) from defects
		where issue = $1 and kind = 'unmerged_head' and head = $2`, issue, head).Scan(&carried); err != nil {
		t.Fatal(err)
	}
	return uint64(carried)
}

// storedInFlight reads the heads the issue's stored close wait names in flight.
func storedInFlight(t *testing.T, issue *record.Issue) []record.WaitHead {
	t.Helper()
	var stored record.StoredWait
	if err := json.Unmarshal(issue.CloseWait, &stored); err != nil {
		t.Fatalf("decode the stored close wait of %s: %v", issue.Key, err)
	}
	return stored.InFlight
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
	pairs map[string]int
}

func (c *comparedPairs) saw(path string) {
	at := strings.Index(path, "/compare/")
	if at < 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pairs == nil {
		c.pairs = map[string]int{}
	}
	c.pairs[path[at+len("/compare/"):]]++
}

func (c *comparedPairs) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.pairs)
}

// calls answers how many requests each base...head comparison took, so a repeated comparison of one
// pair cannot hide behind a set.
func (c *comparedPairs) calls() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := make(map[string]int, len(c.pairs))
	for pair, count := range c.pairs {
		seen[pair] = count
	}
	return seen
}

func seedLiveReason(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue, task, head string, at time.Time) {
	t.Helper()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutDefect(ctx, tx, record.Defect{Issue: issue.Key, Generation: issue.Generation,
			Kind: record.DefectKindUnmergedHead, Head: head, UnmergedTask: task,
			Text: "task " + task + " passed at " + head + ", which no merged head holds", ReportedAt: at})
		return err
	}); err != nil {
		t.Fatalf("seed the reason of %s for %s: %v", issue.Key, head, err)
	}
}

// seedMergedHead records a merge whose final head GitHub confirmed, so the read compares against it
// without asking GitHub for the pull request again.
func seedMergedHead(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue, number int, head string, at time.Time) {
	t.Helper()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: number, Head: head, HeadConfirmed: true, SHA: head,
			Base: "main", Repo: issue.Repo, MergedAt: at})
		return err
	}); err != nil {
		t.Fatalf("seed the merge %d of %s: %v", number, issue.Key, err)
	}
}

// seedMergedPull adds a second merged head of the issue, into base, which the read takes from its
// pull request rows rather than from the one merge snapshot. GitHub confirmed its final head.
func seedMergedPull(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue, number int, base, head string, at time.Time) {
	t.Helper()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: issue.Repo, Number: number}}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number,
			Branch: claim.IssueBranch(issue.Key), Base: base, HeadSHA: head, HeadConfirmed: true, MergeSHA: head,
			State: record.PullRequestMerged, MergedAt: at, Failing: []string{}})
	}); err != nil {
		t.Fatalf("seed the merged pull %d of %s: %v", number, issue.Key, err)
	}
}

// TestAnUnreadableComparisonEndsNoReasonAndOpensNoChange is "unreadable evidence remains held": a
// read whose comparison errors answers nothing, so no reason ends and no change opens from one.
func TestAnUnreadableComparisonEndsNoReasonAndOpensNoChange(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	merged := repo.Commit(t, "other", map[string]string{"other": "elsewhere\n"}, "A head that does not hold it")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.URL.Path, "/compare/") {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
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
	seedLiveReason(t, ctx, pool, records, issue, "t", passed, since)
	seedMergedHead(t, ctx, pool, records, issue, 12, merged, now)
	// The failed read goes through the engine, which is what would end a reason or open a change.
	clock := func() time.Time { return now }
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Clock: clock}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, issue.Project, quietLogger())
	admission.UseClock(clock)
	runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
		dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
		handlers: []intake.Handler{engine, admission}, now: clock}
	row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
	if err := runner.execute(ctx, row); err == nil {
		t.Fatal("the read with an unreadable comparison answered without an error, want the read to fail")
	}
	// The engine took the failed read. Without this, the checks below pass whatever the engine does
	// with a failed read.
	var failure string
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		read, err := records.NewestCheckRead(ctx, tx, issue.Key)
		if read != nil {
			failure = read.Failure
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if failure == "" {
		t.Fatalf("the engine holds no failed read of %s, so this case tests nothing", issue.Key)
	}
	if live := openUnmergedReasons(t, ctx, pool, issue.Key, passed); live != 1 {
		t.Fatalf("after an unreadable comparison %s has %d open reasons, want the one it had", passed, live)
	}
	if proved, _ := endedReason(t, ctx, pool, issue.Key, passed); proved {
		t.Fatalf("an unreadable comparison proved %s", passed)
	}
	if after := storedIssueOf(t, ctx, pool, records, issue.Key); after.NextChange != 0 {
		t.Fatalf("an unreadable comparison opened change %d of %s", after.NextChange, issue.Key)
	}
}

// TestAnUncountedReadEndsNoReason pins the other half of the same rule: an answer the issue's own
// state does not count ends nothing, however held its heads look.
func TestAnUncountedReadEndsNoReason(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	since := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	issue := waitingIssue(t, since, record.StoredWait{Entered: since})
	putOutboxIssue(t, pool, records, issue)
	passed := "1111111111111111111111111111111111111111"
	seedLiveReason(t, ctx, pool, records, issue, "t", passed, since)
	clock := func() time.Time { return now }
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Clock: clock}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, issue.Project, quietLogger())
	admission.UseClock(clock)
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue.Key}, HeldLiveHeads: []string{passed}}
	applyFact(t, pool, "github", "uncounted-read", intake.CloseChecksRead{Issue: issue.Key,
		Generation: issue.Generation + 1, ReadAt: now, Answer: &answer}, engine, admission)
	if live := openUnmergedReasons(t, ctx, pool, issue.Key, passed); live != 1 {
		t.Fatalf("an uncounted read left %s with %d open reasons, want the one it had", passed, live)
	}
	if proved, _ := endedReason(t, ctx, pool, issue.Key, passed); proved {
		t.Fatalf("an uncounted read proved %s", passed)
	}
}

// TestTheReadComparesEachLiveHeadAgainstEachMergedHeadOnce measures the GitHub cost of reading every
// live reason: one comparison per live head per merged head, inside the read that already runs.
func TestTheReadComparesEachLiveHeadAgainstEachMergedHeadOnce(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	first := repo.Commit(t, "one", map[string]string{"one": "work\n"}, "The first task passed")
	second := repo.Commit(t, "two", map[string]string{"two": "work\n"}, "The second task passed")
	third := repo.Commit(t, "three", map[string]string{"three": "work\n"}, "The third task passed")
	mergedA := repo.Commit(t, "mergeda", map[string]string{"a": "elsewhere\n"}, "A merged head holding none of them")
	mergedB := repo.Commit(t, "mergedb", map[string]string{"b": "elsewhere\n"}, "Another merged head holding none of them")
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
	live := []string{first, second, third}
	for i, head := range live {
		seedLiveReason(t, ctx, pool, records, issue, fmt.Sprintf("t%d", i), head, since)
	}
	seedMergedHead(t, ctx, pool, records, issue, 12, mergedA, now)
	seedMergedPull(t, ctx, pool, records, issue, 13, "main", mergedB, now)
	handler := &outboxFactHandler{}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
		dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
		handlers: []intake.Handler{handler}, now: func() time.Time { return now }}
	row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
	if err := runner.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	// One comparison per live reason per merged head, and nothing else: every pair names one live
	// head and one merged head, and there are as many pairs as there are of those.
	merges := []string{mergedA, mergedB}
	got := compares.calls()
	if len(got) != len(live)*len(merges) {
		t.Fatalf("the read compared %d pairs for %d live heads and %d merged heads, want %d: %v",
			len(got), len(live), len(merges), len(live)*len(merges), got)
	}
	// A comparison takes a fixed number of requests of GitHub; what must not happen is a pair asked
	// for twice. The first pair sets the figure and every other pair matches it.
	var each int
	for pair, calls := range got {
		if each == 0 {
			each = calls
		}
		if calls != each {
			t.Fatalf("the read asked for %q %d times and another pair %d times: no pair is compared twice", pair, calls, each)
		}
	}
	if each == 0 {
		t.Fatal("the read compared nothing, so this measures nothing")
	}
	for pair := range got {
		base, head, split := strings.Cut(pair, "...")
		if !split || !(slices.Contains(live, base) && slices.Contains(merges, head) ||
			slices.Contains(merges, base) && slices.Contains(live, head)) {
			t.Fatalf("the read compared %q, which is not one live head against one merged head", pair)
		}
	}
}

// TestTheReadStopsComparingAtTheFirstMergeThatHoldsTheHead: once a merge of the issue holds a head,
// the read asks GitHub about no later merge for it. A later comparison would cost requests and, if
// it failed, would fail a read the first merge had already answered.
func TestTheReadStopsComparingAtTheFirstMergeThatHoldsTheHead(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	holding := repo.Commit(t, "task", map[string]string{"more": "after the task\n"}, "A later commit that holds the task's work")
	holdingToo := repo.Commit(t, "task", map[string]string{"most": "later still\n"}, "A commit after that, which holds it too")
	stray := repo.Commit(t, "other", map[string]string{"other": "elsewhere\n"}, "Another task's head, which no merge holds")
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
	seedLiveReason(t, ctx, pool, records, issue, "default", passed, since)
	// A head no merge holds is compared against every merge, which shows both merges reach the read.
	seedLiveReason(t, ctx, pool, records, issue, "other", stray, since)
	// Both merges of the issue hold the passed head, so whichever the read takes first answers it,
	// and a read that went on would compare the other one too. The test does not depend on the order.
	holders := []string{holding, holdingToo}
	seedMergedHead(t, ctx, pool, records, issue, 12, holding, now)
	seedMergedPull(t, ctx, pool, records, issue, 13, "main", holdingToo, now)
	handler := &outboxFactHandler{}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
		dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
		handlers: []intake.Handler{handler}, now: func() time.Time { return now }}
	row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
	if err := runner.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	unmerged := capturedUnmergedHeads(t, handler)
	if slices.ContainsFunc(unmerged, func(head unmergedHeadEvidence) bool { return head.Head == passed }) {
		t.Fatalf("the read named %s as unmerged, want it held by the merges at %v", passed, holders)
	}
	if !slices.ContainsFunc(unmerged, func(head unmergedHeadEvidence) bool { return head.Head == stray }) {
		t.Fatalf("the read did not name %s as unmerged, and no merge holds it", stray)
	}
	// GitHub is asked about a candidate head against a merged one, as candidate...merged.
	got := compares.calls()
	if len(got) != 3 {
		t.Fatalf("the read compared %d pairs, want 3: %s against each of the merges at %v, and %s against only the first of them, which both hold it: %v",
			len(got), stray, holders, passed, got)
	}
	for _, merged := range holders {
		if got[stray+"..."+merged] == 0 {
			t.Fatalf("the read did not compare %s against the merge at %s: %v", stray, merged, got)
		}
	}
	if got[passed+"..."+holding] == 0 && got[passed+"..."+holdingToo] == 0 {
		t.Fatalf("the read did not compare %s against either merge at %v: %v", passed, holders, got)
	}
}

// TestTheNextChangeTakesOnlyTheHeadsTheReadReported is the selection: a read that answers one head
// and reports another leaves the change holding only the one it reported.
func TestTheNextChangeTakesOnlyTheHeadsTheReadReported(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	answered := repo.Commit(t, "answered", map[string]string{"answered": "work\n"}, "The answered task passed")
	standing := repo.Commit(t, "standing", map[string]string{"standing": "work\n"}, "The standing task passed")
	merged := repo.Commit(t, "answered", map[string]string{"after": "more\n"}, "A merged head holding the answered one")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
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
	seedLiveReason(t, ctx, pool, records, issue, "answered", answered, since)
	seedLiveReason(t, ctx, pool, records, issue, "standing", standing, since)
	seedMergedHead(t, ctx, pool, records, issue, 12, merged, now)
	handler := &outboxFactHandler{}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
		dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
		handlers: []intake.Handler{handler}, now: func() time.Time { return now }}
	row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
	if err := runner.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	reported := capturedUnmergedHeads(t, handler)
	if len(reported) != 1 || reported[0].Head != standing {
		t.Fatalf("the read reported %+v, want only the standing head %s", reported, standing)
	}
	applyRead(t, ctx, pool, records, issue, handler, now)
	if live := openUnmergedReasons(t, ctx, pool, issue.Key, answered); live != 0 {
		t.Fatalf("the answered head %s still has %d open reasons", answered, live)
	}
	if live := openUnmergedReasons(t, ctx, pool, issue.Key, standing); live != 1 {
		t.Fatalf("the standing head %s has %d open reasons, want the one it had", standing, live)
	}
	// The change the standing head opened carries it, and not the answered one.
	after := storedIssueOf(t, ctx, pool, records, issue.Key)
	if after.NextChange == 0 {
		t.Fatalf("the standing head %s opened no change of %s", standing, issue.Key)
	}
	if carried := carriedBy(t, ctx, pool, issue.Key, standing); carried != after.NextChange {
		t.Fatalf("the standing head %s is carried by change %d, want the open change %d", standing, carried, after.NextChange)
	}
	if carried := carriedBy(t, ctx, pool, issue.Key, answered); carried != 0 {
		t.Fatalf("the answered head %s is carried by change %d, want none", answered, carried)
	}
}

// TestAnOpenPullThatClosesUnmergedGetsItsReasonAtTheNextRead drives the whole order on one issue,
// open first: the task's pull request waits in the merge queue and a counted read says nothing
// about its head, then the pull request closes without a merge and the next counted read records
// the reason and opens the change that carries it.
func TestAnOpenPullThatClosesUnmergedGetsItsReasonAtTheNextRead(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	merged := repo.Commit(t, "other", map[string]string{"other": "elsewhere\n"}, "A merged head that does not hold it")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if !repo.Handler(w, req) {
			githubtest.Unexpected(t, w, req)
		}
	}})
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	since := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
	now := since.Add(time.Hour)
	issue := waitingIssue(t, since, record.StoredWait{Entered: since})
	issue.Phase, issue.Status, issue.DispatchStatus = phase.Verifying, "testing", "testing"
	putOutboxIssue(t, pool, records, issue)
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenAt: since}
	tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "t", PlanVersion: 1,
		BlockText: "Task t.", State: record.TaskWaiting}}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
			return err
		}
		return records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "t", passed)
	}); err != nil {
		t.Fatalf("store the plan of %s: %v", issue.Key, err)
	}
	seedMergedHead(t, ctx, pool, records, issue, 12, merged, now)
	// The task's own pull request holds the passed head and waits in the queue.
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 13,
			Branch: claim.IssueBranch(issue.Key), Base: "main", HeadSHA: passed, State: record.PullRequestOpen,
			Failing: []string{}})
	}); err != nil {
		t.Fatalf("store the queued pull request of %s: %v", issue.Key, err)
	}
	clock := func() time.Time { return now }
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Clock: clock}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, issue.Project, quietLogger())
	admission.UseClock(clock)
	handlers := []intake.Handler{engine, admission}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
		dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
		handlers: handlers, now: clock}
	read := func(id int64) {
		t.Helper()
		now = now.Add(time.Minute)
		row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
		row.ID = id
		if err := runner.execute(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	read(81)
	if live := openUnmergedReasons(t, ctx, pool, issue.Key, passed); live != 0 {
		t.Fatalf("the read while the pull request waited recorded %d reasons for %s, want none", live, passed)
	}
	queued := storedIssueOf(t, ctx, pool, records, issue.Key)
	if queued.NextChange != 0 {
		t.Fatalf("the read while the pull request waited opened change %d of %s", queued.NextChange, issue.Key)
	}
	// The head is in flight, so it holds the close: the issue cannot close on a read that said
	// nothing about it.
	if queued.ClosedOnChecksAt != nil || queued.Phase != phase.Verifying {
		t.Fatalf("the read while the pull request waited left %s in %s with close marker %v, want it held in verifying",
			issue.Key, queued.Phase, queued.ClosedOnChecksAt)
	}
	// The stored wait names the head in flight, which is what close-wait.md and /state show.
	at81 := now
	pending := storedInFlight(t, queued)
	if len(pending) != 1 || pending[0].Head != passed || !pending[0].Since.Equal(at81) {
		t.Fatalf("the stored wait of %s names %+v in flight, want %s since %s", issue.Key, pending, passed, at81)
	}
	// A second read while the pull request still waits keeps the time the head has stood since.
	read(82)
	if pending := storedInFlight(t, storedIssueOf(t, ctx, pool, records, issue.Key)); len(pending) != 1 || !pending[0].Since.Equal(at81) {
		t.Fatalf("after a second read the stored wait of %s names %+v in flight, want %s since %s", issue.Key, pending, passed, at81)
	}
	applyFact(t, pool, "github", "pull-closed", intake.PullRequestClosed{
		Repo: issue.Repo, Number: 13, HeadSHA: passed, UpdatedAt: now, ClosedAt: now,
	}, handlers...)
	read(83)
	if live := openUnmergedReasons(t, ctx, pool, issue.Key, passed); live != 1 {
		t.Fatalf("after the pull request closed unmerged, %s has %d open reasons, want one", passed, live)
	}
	after := storedIssueOf(t, ctx, pool, records, issue.Key)
	if after.NextChange == 0 {
		t.Fatalf("the recorded reason for %s opened no change of %s", passed, issue.Key)
	}
}

// capturedInFlightHeads reads the heads the read found an open pull request of the issue still
// holds, which this release separates from the heads no merge holds.
func capturedInFlightHeads(t *testing.T, handler *outboxFactHandler) []unmergedHeadEvidence {
	t.Helper()
	facts := handler.facts()
	if len(facts) != 1 {
		t.Fatalf("the read carried %#v, want one fact", facts)
	}
	fact, ok := facts[0].(intake.CloseChecksRead)
	if !ok || fact.Answer == nil {
		t.Fatalf("the read carried %#v, want an answered read of the checks", facts[0])
	}
	wire, err := json.Marshal(fact.Answer)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		InFlight []unmergedHeadEvidence `json:"in_flight"`
	}
	if err := json.Unmarshal(wire, &answer); err != nil {
		t.Fatal(err)
	}
	return answer.InFlight
}

// TestARepeatedCandidateHeadIsComparedOnce is the other half of the cost: the plan's passed head and
// a live reason can name the same commit, which is INFRA-9633's own shape, and the read must ask
// GitHub about it once.
func TestARepeatedCandidateHeadIsComparedOnce(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	merged := repo.Commit(t, "other", map[string]string{"other": "elsewhere\n"}, "A merged head that does not hold it")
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
	version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenAt: since}
	tasks := []record.PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "t", PlanVersion: 1,
		BlockText: "Task t.", State: record.TaskWaiting}}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, version, tasks, nil); err != nil {
			return err
		}
		return records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, "t", passed)
	}); err != nil {
		t.Fatalf("store the plan of %s: %v", issue.Key, err)
	}
	// The same commit reaches the read twice: once as the task's passed head and once as the head of
	// a reason already recorded for it.
	seedLiveReason(t, ctx, pool, records, issue, "t", passed, since)
	seedMergedHead(t, ctx, pool, records, issue, 12, merged, now)
	handler := &outboxFactHandler{}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
		dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
		handlers: []intake.Handler{handler}, now: func() time.Time { return now }}
	row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
	if err := runner.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	got := compares.calls()
	if len(got) != 1 {
		t.Fatalf("the read compared %d pairs for one repeated head and one merged head, want one: %v", len(got), got)
	}
	for pair, calls := range got {
		// In this repository's handler one comparison is one request, so a pair asked for twice
		// shows as two.
		if calls != 1 {
			t.Fatalf("the read asked for %q %d times, want once", pair, calls)
		}
	}
	// The head reaches the answer once as well.
	named := 0
	for _, head := range capturedUnmergedHeads(t, handler) {
		if head.Head == passed {
			named++
		}
	}
	if named != 1 {
		t.Fatalf("the read named %s %d times among the unmerged heads, want once", passed, named)
	}
}

// TestAnOwnMergeIntoAnyBranchHoldsItsHeadAndEndsItsReason: the issue's own merge is its merge,
// whatever base it went into, so it answers the head it holds, by equality or by ancestry. A child
// merged into its parent's branch has no unmerged head, so no reason is recorded and no change
// opens, and a reason the head already had ends: its merges never include the parent's later merge
// into the default branch, so no other merge could ever end it. A merge that does not hold the head
// leaves the reason standing, and the change takes it.
func TestAnOwnMergeIntoAnyBranchHoldsItsHeadAndEndsItsReason(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	holding := repo.Commit(t, "task", map[string]string{"more": "after the task\n"}, "A later commit that holds the task's work")
	missing := repo.Commit(t, "other", map[string]string{"other": "elsewhere\n"}, "A commit that does not hold it")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if !repo.Handler(w, req) {
			githubtest.Unexpected(t, w, req)
		}
	}})
	parent := claim.IssueBranch("LEGION-300")
	for _, tc := range []struct {
		name     string
		base     string
		at       string
		pullBase string
		pullAt   string
		reason   bool
		named    bool
	}{
		{name: "merged into its parent's branch at the head, the head is no unmerged head", base: parent, at: passed},
		{name: "merged into its parent's branch at a commit that holds it, the head is no unmerged head", base: parent, at: holding},
		{name: "merged into its parent's branch at the head, a reason it had ends", base: parent, at: passed, reason: true},
		{name: "merged into its parent's branch at a commit that holds it, a reason it had ends", base: parent, at: holding, reason: true},
		{name: "merged into main at a commit that does not hold it and into its parent's branch at one that does, a reason it had ends",
			base: "main", at: missing, pullBase: parent, pullAt: holding, reason: true},
		// The mirror of the case above: the merge that holds the head is read first, so a read that
		// let the last merge decide would name the head.
		{name: "merged into its parent's branch at a commit that holds it and into main at one that does not, a reason it had ends",
			base: parent, at: holding, pullBase: "main", pullAt: missing, reason: true},
		{name: "control: merged into its parent's branch at a commit that does not hold it, a reason it had stands", base: parent, at: missing, reason: true, named: true},
		{name: "control: merged into main at the head, the head is no unmerged head", base: "main", at: passed},
		{name: "control: merged into main at the head, a reason it had ends", base: "main", at: passed, reason: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			since := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)
			now := since.Add(time.Hour)
			issue := waitingIssue(t, since, record.StoredWait{Entered: since})
			putOutboxIssue(t, pool, records, issue)
			// The seeded plan's one task is the task that merges, so a read that closes the issue
			// finds it; a second task would leave the close no task to merge.
			const task = "default"
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, task, passed); err != nil {
					return err
				}
				// The issue's own pull request merged, into the base of the case at the commit of the case.
				_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: 12, Head: tc.at, HeadConfirmed: true, SHA: tc.at,
					Base: tc.base, Repo: issue.Repo, MergedAt: now})
				return err
			}); err != nil {
				t.Fatalf("store the passed head and the merge of %s: %v", issue.Key, err)
			}
			if tc.pullAt != "" {
				seedMergedPull(t, ctx, pool, records, issue, 13, tc.pullBase, tc.pullAt, now)
			}
			if tc.reason {
				seedLiveReason(t, ctx, pool, records, issue, task, passed, since)
			}
			handler := &outboxFactHandler{}
			runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
				dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
				handlers: []intake.Handler{handler}, now: func() time.Time { return now }}
			row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
			if err := runner.execute(ctx, row); err != nil {
				t.Fatal(err)
			}
			named := slices.ContainsFunc(capturedUnmergedHeads(t, handler), func(head unmergedHeadEvidence) bool {
				return head.Head == passed
			})
			if named != tc.named {
				t.Fatalf("the read named %s as unmerged = %t, want %t", passed, named, tc.named)
			}
			applyRead(t, ctx, pool, records, issue, handler, now)
			want := 0
			if tc.named {
				want = 1
			}
			if live := openUnmergedReasons(t, ctx, pool, issue.Key, passed); live != want {
				t.Fatalf("after the read %s has %d open reasons, want %d", passed, live, want)
			}
			after := storedIssueOf(t, ctx, pool, records, issue.Key)
			if (after.NextChange != 0) != tc.named {
				t.Fatalf("after the read %s has change %d, want a change opened = %t", issue.Key, after.NextChange, tc.named)
			}
			// The change that opens is the reason's own: it carries the head.
			if tc.named {
				if carried := carriedBy(t, ctx, pool, issue.Key, passed); carried != after.NextChange {
					t.Fatalf("the reason for %s is carried by change %d, want the open change %d", passed, carried, after.NextChange)
				}
			}
		})
	}
}

// TestACarriedReasonEndsOnItsChangesMergeIntoAnotherBranch is the loop the two reviews of d667ada
// found: a change carried the reason and merged into the parent's branch at a commit that holds the
// head. That merge ends the reason, as main did for a carried reason, and the issue closes. Judging
// it only against merges into the default branch named the head unmerged again, recorded the reason
// again and opened one empty change after another.
func TestACarriedReasonEndsOnItsChangesMergeIntoAnotherBranch(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	holding := repo.Commit(t, "task", map[string]string{"more": "the change\n"}, "The change's merge, which holds the task's work")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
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
	seedLiveReason(t, ctx, pool, records, issue, "default", passed, since)
	// The change of this generation carried the reason and merged.
	if _, err := pool.Exec(ctx, `update defects set carried_by = $2, merged_at = $3
		where issue = $1 and kind = 'unmerged_head' and head = $4`, issue.Key, int64(issue.Generation), now, passed); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: 72, Head: holding, HeadConfirmed: true, SHA: holding,
			Base: claim.IssueBranch("LEGION-300"), Repo: issue.Repo, MergedAt: now})
		return err
	}); err != nil {
		t.Fatalf("store the change's merge of %s: %v", issue.Key, err)
	}
	readThroughTheEngine(t, ctx, pool, records, issue, api, now.Add(time.Minute))
	if proved, reason := endedReason(t, ctx, pool, issue.Key, passed); !proved || reason != record.DefectHeadMerged {
		t.Fatalf("after the read %s is proved = %t with withdraw reason %q, want it ended as %q", passed, proved, reason, record.DefectHeadMerged)
	}
	after := storedIssueOf(t, ctx, pool, records, issue.Key)
	if after.NextChange != 0 {
		t.Fatalf("the carried reason for %s opened change %d of %s again", passed, after.NextChange, issue.Key)
	}
	if after.ClosedOnChecksAt == nil {
		t.Fatalf("after the read %s stands in %s with no close marker, want it closed", issue.Key, after.Phase)
	}
}

func seedOpenPull(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue, number int, head string) {
	t.Helper()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number,
			Branch: claim.IssueBranch(issue.Key), Base: "main", HeadSHA: head, State: record.PullRequestOpen, Failing: []string{}})
	}); err != nil {
		t.Fatalf("seed the open pull %d of %s: %v", number, issue.Key, err)
	}
}

// readThroughTheEngine runs one read of the issue's checks whose fact the engine and admission take,
// as the outbox does.
func readThroughTheEngine(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue,
	githubAPI string, now time.Time,
) {
	t.Helper()
	clock := func() time.Time { return now }
	engine := workflow.New(records, workflow.Config{Project: issue.Project, Repositories: testRepositories, Clock: clock}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, issue.Project, quietLogger())
	admission.UseClock(clock)
	runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: githubAPI,
		dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
		handlers: []intake.Handler{engine, admission}, now: clock}
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)); err != nil {
		t.Fatal(err)
	}
}

// TestAPendingHeadsOwnReasonOpensNoChange is a reason recorded before this change, or by a release
// rolled back to, whose head an open pull request of the issue still holds. The counted read reports
// the head in flight, so the reason stands but opens no change, and the close waits for the head.
func TestAPendingHeadsOwnReasonOpensNoChange(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	passed := repo.Commit(t, "task", map[string]string{"task": "work\n"}, "The task passed")
	merged := repo.Commit(t, "other", map[string]string{"other": "elsewhere\n"}, "A merged head that does not hold it")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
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
	seedLiveReason(t, ctx, pool, records, issue, "default", passed, since)
	seedMergedHead(t, ctx, pool, records, issue, 12, merged, now)
	seedOpenPull(t, ctx, pool, records, issue, 13, passed)
	readThroughTheEngine(t, ctx, pool, records, issue, api, now)
	if live := openUnmergedReasons(t, ctx, pool, issue.Key, passed); live != 1 {
		t.Fatalf("after the read %s has %d open reasons, want the one it had", passed, live)
	}
	after := storedIssueOf(t, ctx, pool, records, issue.Key)
	if after.NextChange != 0 {
		t.Fatalf("the reason of the pending head %s opened change %d of %s", passed, after.NextChange, issue.Key)
	}
	if after.ClosedOnChecksAt != nil || after.Phase != phase.Verifying {
		t.Fatalf("the read left %s in %s with close marker %v, want it held in verifying", issue.Key, after.Phase, after.ClosedOnChecksAt)
	}
	if pending := storedInFlight(t, after); len(pending) != 1 || pending[0].Head != passed {
		t.Fatalf("the stored wait of %s names %+v in flight, want %s", issue.Key, pending, passed)
	}
}

// TestAChangeForAnotherHeadLeavesAPendingHeadsReasonBehind has two live reasons: an open pull request
// of the issue still holds the first head, and no merge holds the second. The change the second
// opens carries it and not the first, which stays a reason of its own.
func TestAChangeForAnotherHeadLeavesAPendingHeadsReasonBehind(t *testing.T) {
	t.Parallel()
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	repo.Commit(t, "main", map[string]string{"README": "widgets\n"}, "The first state")
	pending := repo.Commit(t, "pending", map[string]string{"pending": "work\n"}, "The pending task passed")
	standing := repo.Commit(t, "standing", map[string]string{"standing": "work\n"}, "The standing task passed")
	merged := repo.Commit(t, "other", map[string]string{"other": "elsewhere\n"}, "A merged head that holds neither")
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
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
	seedLiveReason(t, ctx, pool, records, issue, "pending", pending, since)
	seedLiveReason(t, ctx, pool, records, issue, "standing", standing, since)
	seedMergedHead(t, ctx, pool, records, issue, 12, merged, now)
	seedOpenPull(t, ctx, pool, records, issue, 13, pending)
	readThroughTheEngine(t, ctx, pool, records, issue, api, now)
	after := storedIssueOf(t, ctx, pool, records, issue.Key)
	if after.NextChange == 0 {
		t.Fatalf("the standing head %s opened no change of %s", standing, issue.Key)
	}
	if carried := carriedBy(t, ctx, pool, issue.Key, standing); carried != after.NextChange {
		t.Fatalf("the standing head %s is carried by change %d, want the open change %d", standing, carried, after.NextChange)
	}
	if carried := carriedBy(t, ctx, pool, issue.Key, pending); carried != 0 {
		t.Fatalf("the pending head %s is carried by change %d, want none", pending, carried)
	}
	if live := openUnmergedReasons(t, ctx, pool, issue.Key, pending); live != 1 {
		t.Fatalf("the pending head %s has %d open reasons, want the one it had", pending, live)
	}
}
