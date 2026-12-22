package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/githubrest"
	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The outbox's descriptors build a registry with one entry for every kind the outbox runs, the
// kinds of every lane (record.OutboxLanes), and nothing else. The test plants the two mistakes the
// registry refuses in the production list itself: the list less the notice's descriptor is refused
// naming notice, and the list with the notice's descriptor twice is refused naming it.
func TestEveryEffectKindHasOneDescriptor(t *testing.T) {
	t.Parallel()
	t.Run("the retired kind has no producer lane", func(t *testing.T) {
		const kind = "agent_message"
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		row := record.OutboxRow{Kind: kind, Issue: "LEGION-1", NextAt: microClock().Now(),
			Payload: json.RawMessage(`{"role":"implementer","session":"ses_implementer","text":"Thanks."}`)}
		err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.Enqueue(ctx, tx, row)
		})
		if err == nil || !strings.Contains(err.Error(), "enqueue agent_message: outbox kind has no lane") {
			t.Errorf("enqueue of %s returned %v, want no outbox lane", kind, err)
		}
	})
	kinds := outboxKinds()
	entries := (&outbox{}).descriptors()
	if _, err := outboxkit.NewRegistry(kinds, entries...); err != nil {
		t.Fatalf("the registry of the outbox's descriptors: %v", err)
	}
	if len(entries) != len(kinds) {
		t.Fatalf("the outbox has %d descriptors for %d kinds, want one for each", len(entries), len(kinds))
	}
	var withoutNotice []outboxkit.Entry
	var notice outboxkit.Entry
	for _, entry := range entries {
		if entry.Kind() == record.OutboxKindNotice {
			notice = entry
			continue
		}
		withoutNotice = append(withoutNotice, entry)
	}
	for _, tc := range []struct {
		name    string
		entries []outboxkit.Entry
		want    error
	}{
		{"the descriptors less the notice's", withoutNotice, outboxkit.ErrNoDescriptor},
		{"the descriptors with the notice's twice", append(append([]outboxkit.Entry(nil), entries...), notice), outboxkit.ErrTwoDescriptors},
	} {
		if registry, err := outboxkit.NewRegistry(kinds, tc.entries...); registry != nil || !errors.Is(err, tc.want) || !strings.Contains(err.Error(), string(record.OutboxKindNotice)) {
			t.Errorf("%s: NewRegistry = %v, %v; want no registry and %v naming %s", tc.name, registry, err, tc.want, record.OutboxKindNotice)
		}
	}
}

// The four kinds that spend the implement App's GitHub budgets are deferred behind a rate limit
// another row met on either budget, and no other kind is; the record lane's writes, the role
// holders' publication, the project controller's and the outage write wait on a Dispatch router's
// 404 for their write, and no other kind does. Both sets are written out here rather than read from
// the descriptors, so a descriptor that drops or gains one fails naming its kind.
func TestEachKindsBudgetsAndRouteWaitAreTheOutboxsRules(t *testing.T) {
	t.Parallel()
	spends := map[record.OutboxKind]bool{record.OutboxKindIssueBranch: true, record.OutboxKindTaskBranch: true,
		record.OutboxKindTaskPullRequestsClose: true, record.OutboxKindMergeRead: true}
	waits := map[record.OutboxKind]bool{record.OutboxKindStepRecord: true, record.OutboxKindPlanRecord: true,
		record.OutboxKindAttestationRecord:  true,
		record.OutboxKindRoleHoldersPublish: true, record.OutboxKindProjectControllerPublish: true, record.OutboxKindCoreOutage: true}
	for _, kind := range outboxKinds() {
		var want []githubrest.Budget
		if spends[kind] {
			want = []githubrest.Budget{githubrest.BudgetCore, githubrest.BudgetSecondary}
		}
		if got := testEffects().Budgets(kind); !slices.Equal(got, want) {
			t.Errorf("Budgets(%s) = %v, want %v", kind, got, want)
		}
		if got := testEffects().RouteWait(kind); got != waits[kind] {
			t.Errorf("RouteWait(%s) = %t, want %t", kind, got, waits[kind])
		}
	}
}

// A task-branch row whose run meets GitHub's rate limit on the core budget holds back every row
// whose kind spends that budget (its descriptor's Budgets, read by deferral): a due close of task
// pull requests runs nothing and is due again at the limit's end, with a cause that names the
// task-branch row. A due merge-queue read, whose kind spends no budget, is not held. LEGION-208 is
// recorded at the close's generation, so the close's validator (validateGeneration) passes and
// only the deferral keeps its executor from running; the runner's token source refuses every mint,
// so a close that ran would fail its row (branchClient) rather than reach GitHub.
func TestARowWaitsBehindAnotherRowsGitHubRateLimit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner := &outbox{pool: pool, records: records, log: quietLogger(), project: "legion", dispatchProject: "LEGION", now: func() time.Time { return now },
		tokens: refusingOwnerTokens{}}
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Work", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"})
	var mu sync.Mutex
	var executed []record.OutboxKind
	runner.beforeExecute = func(row record.OutboxRow) {
		mu.Lock()
		defer mu.Unlock()
		executed = append(executed, row.Kind)
	}
	queued := func(payload record.OutboxPayload) record.OutboxRow {
		t.Helper()
		row := mustOutboxRow(t, "LEGION-208", payload, now)
		enqueueOutbox(t, pool, records, row)
		if err := pool.QueryRow(ctx, "select id from outbox where kind = $1", string(row.Kind)).Scan(&row.ID); err != nil {
			t.Fatalf("read the %s row: %v", row.Kind, err)
		}
		return row
	}
	state := func(row record.OutboxRow) (time.Time, string) {
		t.Helper()
		var nextAt time.Time
		var lastError string
		if err := pool.QueryRow(ctx, "select next_at, coalesce(last_error, '') from outbox where id = $1", row.ID).Scan(&nextAt, &lastError); err != nil {
			t.Fatalf("read the %s row after its run: %v; want it still queued", row.Kind, err)
		}
		return nextAt, lastError
	}
	// The task branch's run meets the limit: settle reads the limit off its error (noteLimit).
	branch := queued(record.TaskBranch{Generation: 1, Task: "T1", Attempt: 1})
	branch.LeaseToken = leaseOutboxRow(t, pool, branch.ID)
	limited := &githubrest.Answer{Method: http.MethodPost, Path: "/repos/acme/widgets/git/refs", Status: http.StatusTooManyRequests, RateLimited: true,
		RetryAfter: 10 * time.Minute, Budget: githubrest.BudgetCore}
	runner.settle(ctx, branch, fmt.Errorf("create the task branch: %w", limited))
	if _, lastError := state(branch); !strings.Contains(lastError, "create the task branch") {
		t.Fatalf("the task branch row after the limit has %q; want it retried with the limit's error", lastError)
	}
	until := now.Add(10 * time.Minute)
	closing := queued(record.TaskPullRequestsClose{Generation: 1, Numbers: []int{7}, Comment: "Closed: the task was redone."})
	if err := runner.runRow(ctx, closing); err != nil {
		t.Fatalf("run the close of task pull requests: %v", err)
	}
	behind := fmt.Sprintf("behind row %d's GitHub rate limit", branch.ID)
	if nextAt, lastError := state(closing); !nextAt.Equal(until) || !strings.Contains(lastError, behind) {
		t.Errorf("the close of task pull requests is due at %s with %q; want due at the limit's end %s, %s", nextAt, lastError, until, behind)
	}
	read := queued(record.MergeQueueRead{Repo: "acme/widgets", Number: 7, Head: "abc123"})
	if err := runner.runRow(ctx, read); err != nil {
		t.Fatalf("run the merge-queue read: %v", err)
	}
	var left int
	if err := pool.QueryRow(ctx, "select count(*) from outbox where id = $1", read.ID).Scan(&left); err != nil {
		t.Fatalf("read the merge-queue read after its run: %v", err)
	}
	if left != 0 {
		if nextAt, lastError := state(read); nextAt.Equal(until) || strings.Contains(lastError, "GitHub rate limit") {
			t.Fatalf("the merge-queue read is due at %s with %q; want it run, not held behind the limit", nextAt, lastError)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if slices.Contains(executed, record.OutboxKindTaskPullRequestsClose) {
		t.Fatalf("executors ran for %v; want the close of task pull requests held behind the limit", executed)
	}
}

// testEffects is the registry of the outbox's descriptors, whose retry rules do not depend on the
// outbox the descriptors are built on.
var testEffects = sync.OnceValue(func() *outboxkit.Registry { return (&outbox{}).effects() })

// permanentRefusal is whether the outbox finishes row refused on err rather than retrying it: its
// kind's descriptor's rule (outboxkit.Registry.Permanent).
func permanentRefusal(row record.OutboxRow, err error) bool {
	return testEffects().Permanent(row, err)
}
