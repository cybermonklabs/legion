package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestTheProductionBootSettlesARecoveryItsLastRunLeftPreparing: a daemon that stops while it stages
// a repository recovery leaves a generation preparing and its rows behind. The boot of the next
// daemon is reconcileTaskAdmissionAtBoot, which the daemon's start calls; nothing else runs at a
// boot. That boot discards the interrupted generation and removes its rows in bounded batches, so
// the staged listing of a daemon that stopped does not stay in the database for the life of the
// next one. The control is the count before the boot: the generation and its row are there.
func TestTheProductionBootSettlesARecoveryItsLastRunLeftPreparing(t *testing.T) {
	t.Parallel()
	const hidden = "CAPTURE-101"
	pool := isolatedOutboxPool(t)
	before := copyRuntime(t, pool, &copyBoard{}, 1)
	generation, err := before.stageRecoveryListing(t.Context(), []dispatch.IssueSummary{{Key: hidden, Status: "done", LastSeq: 7}})
	if err != nil {
		t.Fatal(err)
	}
	var staged int
	if err := pool.QueryRow(t.Context(), `select count(*) from dispatch_recovery_rows where generation = $1 and key = $2`,
		generation, hidden).Scan(&staged); err != nil || staged != 1 {
		t.Fatalf("the stopped daemon left %d staged observations (%v), want one: the boot would settle nothing", staged, err)
	}

	next := copyRuntime(t, pool, &copyBoard{listing: []map[string]any{
		boardSummary(hidden, "backlog", 8, nil, "A"),
	}}, 1)
	next.consumers = bootClaimConsumers(t, pool)
	next.taskIssues = &taskIssueQueue{work: next}
	if err := next.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
		t.Fatal(err)
	}

	if err := pool.QueryRow(t.Context(), `select count(*) from dispatch_recovery_generations where id = $1`,
		generation).Scan(&staged); err != nil || staged != 0 {
		t.Fatalf("the production boot left %d interrupted generations (%v), want none", staged, err)
	}
	if err := pool.QueryRow(t.Context(), `select count(*) from dispatch_recovery_rows where generation = $1`,
		generation).Scan(&staged); err != nil || staged != 0 {
		t.Fatalf("the production boot left %d rows of the interrupted generation (%v), want none", staged, err)
	}
}

// foldFailsAfterPublishing fails the first copy of a published generation into the base tables, and
// answers every call after it as the store does.
type foldFailsAfterPublishing struct {
	record.Store
	published bool
	failed    bool
}

func (f *foldFailsAfterPublishing) PublishDispatchRecovery(ctx context.Context, tx pgx.Tx, generation int64) error {
	if err := f.Store.PublishDispatchRecovery(ctx, tx, generation); err != nil {
		return err
	}
	f.published = true
	return nil
}

func (f *foldFailsAfterPublishing) ReclaimDispatchRecovery(ctx context.Context, tx pgx.Tx, project string, limit int) (bool, error) {
	if f.published && !f.failed {
		f.failed = true
		return false, fmt.Errorf("the copy of the published generation of %s failed", project)
	}
	return f.Store.ReclaimDispatchRecovery(ctx, tx, project, limit)
}

// TestTheRefresherCopiesWhatAFailedRecoveryFoldLeftWithoutAnotherListing: the copy of a published
// recovery generation into the base tables can fail for a moment. The rows it leaves are in no
// listing and in no repository's recovery, so once the last repository settles nothing would ever
// list them again; the refresh loop retries that copy on a reason of its own instead. The control
// is the listing count, which must not rise: the retry reads Dispatch for nothing.
func TestTheRefresherCopiesWhatAFailedRecoveryFoldLeftWithoutAnotherListing(t *testing.T) {
	t.Parallel()
	w, client, _, _, _ := bootingRepositoryRig(t, &installations{}, withReads(func(reads *repositoryReadBounds) {
		reads.retry.Initial, reads.retry.Max = 10*time.Millisecond, 50*time.Millisecond
	}))
	w.recovering = map[string]bool{"zeta/tools": true}
	const closed = "LEGION-83000"
	client.show(issue(closed, "zeta/tools", "done", true, "", 1))
	failing := &foldFailsAfterPublishing{Store: w.records}
	w.records = failing

	w.recoverRepositories(t.Context())

	if !failing.failed {
		t.Fatal("no copy of the published generation failed, so the retry would prove nothing")
	}
	if left := rowCount(t, w, `select count(*) from dispatch_recovery_rows`); left == 0 {
		t.Fatal("the failed copy left no row behind, so the retry has nothing to copy")
	}
	if !w.owesRecoveryReclaim() {
		t.Fatal("the failed copy left nothing owed, so the refresh loop arms no retry")
	}
	if pending := w.recoveringReasons(); len(pending) != 0 {
		t.Fatalf("the recovery still owes %v, so another listing would copy the rows and the test would prove nothing", pending)
	}
	listed := client.listingCount()

	run, cancel := context.WithCancel(t.Context())
	defer cancel()
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		w.refreshRepositories(run)
	}()
	testwait.Eventually(t, "the refresher to copy what the failed fold left into the base tables", func() bool {
		return rowCount(t, w, `select count(*) from dispatch_recovery_rows`) == 0
	})
	cancel()
	testwait.Receive(t, "the refresher to return after the cancel", refreshed)

	if w.owesRecoveryReclaim() {
		t.Error("the copy the refresher ran left the rows owed again")
	}
	if got := client.listingCount(); got != listed {
		t.Errorf("the refresher listed Dispatch %d times, want the %d of the recovery: the retry needs no listing", got, listed)
	}
	if status := rowCount(t, w, `select count(*) from dispatch_issues where key = '`+closed+`' and status = 'done'`); status != 1 {
		t.Errorf("the base table holds %d done rows for %s, want the one the fold copies", status, closed)
	}
}
