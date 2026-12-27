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

func seedMergedHead(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue, number int, head string, at time.Time) {
	t.Helper()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: number, Head: head, SHA: head,
			Base: "main", Repo: issue.Repo, MergedAt: at})
		return err
	}); err != nil {
		t.Fatalf("seed the merge %d of %s: %v", number, issue.Key, err)
	}
}

// seedMergedPull adds a second merged head of the issue, which the read takes from its pull request
// rows rather than from the one merge snapshot.
func seedMergedPull(t *testing.T, ctx context.Context, pool *store.Pool, records record.Store, issue record.Issue, number int, head string, at time.Time) {
	t.Helper()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: issue.Repo, Number: number}}); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: number,
			Branch: claim.IssueBranch(issue.Key), Base: "main", HeadSHA: head, MergeSHA: head,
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
	handler := &outboxFactHandler{}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, tokens: roleTokens{}, githubAPI: api,
		dispatch: &closeReadBoard{outboxDispatch: &outboxDispatch{}, results: dispatch.IssueResults{Issue: issue.Key}},
		handlers: []intake.Handler{handler}, now: func() time.Time { return now }}
	row := mustOutboxRow(t, issue.Key, record.CloseRead{Generation: issue.Generation}, now)
	if err := runner.execute(ctx, row); err == nil {
		t.Fatal("the read with an unreadable comparison answered without an error, want the read to fail")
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
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue.Key}, HeldCarriedHeads: []string{passed}}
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
	seedMergedPull(t, ctx, pool, records, issue, 13, mergedB, now)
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
	applyFact(t, pool, "github", "pull-closed", intake.PullRequestClosed{
		Repo: issue.Repo, Number: 13, HeadSHA: passed, UpdatedAt: now, ClosedAt: now,
	}, handlers...)
	read(82)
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
		if calls < 1 {
			t.Fatalf("the read recorded %q with %d calls: a measurement of nothing", pair, calls)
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
