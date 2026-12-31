package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// TestTheProductionBootSettlesARecoveryItsLastRunLeftPreparing: a daemon that stops while it stages
// a repository recovery leaves a generation preparing and its rows behind. The boot of the next
// daemon is admitAtBoot, which the daemon's start calls; nothing else runs at a boot. That boot
// discards the interrupted generation and removes its rows in bounded batches, so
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
	if err := next.admitAtBoot(t.Context(), quietLogger(), admissionReconcileBound); err != nil {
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

func TestTheBootsRefillLeavesNoPublishedRecoveryToFoldBack(t *testing.T) {
	t.Parallel()
	const gone, listed = "CAPTURE-103", "CAPTURE-104"
	pool := isolatedOutboxPool(t)
	before := copyRuntime(t, pool, &copyBoard{}, 1)
	generation, err := before.stageRecoveryListing(t.Context(), []dispatch.IssueSummary{{Key: gone, Status: "todo", LastSeq: 7}})
	if err != nil {
		t.Fatal(err)
	}
	if err := before.recoveryMirrorTransaction(t.Context(), "publish the recovery a stopped daemon left unfolded", func(ctx context.Context, tx pgx.Tx) error {
		return before.records.PublishDispatchRecovery(ctx, tx, generation)
	}); err != nil {
		t.Fatal(err)
	}
	var other int64
	if err := pool.QueryRow(t.Context(), `insert into dispatch_recovery_generations (project, listing, state)
		values ('OTHER', 'other', 'published') returning id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		fmt.Sprintf(`insert into dispatch_recovery_rows (generation, key, seq, status, parent, blockers, labels, rank, claimed_by, claim_seq)
			values (%d, 'OTHER-1', 3, 'todo', null, '{}', '{}', '', '', 0)`, other),
		`insert into dispatch_issues (key, project, status, blockers, dispatch_seq) values ('` + gone + `', 'CAPTURE', 'todo', '{}', 5)`,
		`insert into dispatch_issue_refills (project) values ('CAPTURE') on conflict (project) do update set refilled_at = null`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if seen := rowCount(t, before, `select count(*) from dispatch_mirror_rows(array['`+gone+`'])`); seen != 1 {
		t.Fatalf("the copy shows %s %d times before the boot, want once: the boot would remove nothing", gone, seen)
	}

	next := copyRuntime(t, pool, &copyBoard{listing: []map[string]any{
		boardSummary(listed, "backlog", 8, nil, "A"),
	}}, 1)
	next.consumers = bootClaimConsumers(t, pool)
	next.taskIssues = &taskIssueQueue{work: next}
	if err := next.admitAtBoot(t.Context(), quietLogger(), admissionReconcileBound); err != nil {
		t.Fatal(err)
	}

	if stamped := rowCount(t, next, `select count(*) from dispatch_issue_refills where project = 'CAPTURE' and refilled_at is not null`); stamped != 1 {
		t.Fatalf("the boot stamped %d refill marks of CAPTURE, want 1", stamped)
	}
	if seen := rowCount(t, next, `select count(*) from dispatch_mirror_rows(array['`+gone+`'])`); seen != 0 {
		t.Fatalf("the copy shows %s %d times after the boot's refill, want none: Dispatch's listing no longer holds it, and the recovery the last run published must not write it back", gone, seen)
	}
	if seen := rowCount(t, next, `select count(*) from dispatch_issues where key = '`+listed+`'`); seen != 1 {
		t.Fatalf("the copy holds %s %d times after the boot, want the listed row once", listed, seen)
	}
	if left := rowCount(t, next, fmt.Sprintf(`select count(*) from dispatch_recovery_generations where id = %d`, generation)); left != 0 {
		t.Fatalf("the boot left %d of CAPTURE's recovery generations, want none", left)
	}
	if kept := rowCount(t, next, fmt.Sprintf(`select count(*) from dispatch_recovery_rows r join dispatch_recovery_generations g on g.id = r.generation
		where g.id = %d and g.state = 'published'`, other)); kept != 1 {
		t.Fatalf("OTHER's published generation holds %d rows after CAPTURE's boot, want its one", kept)
	}
}

// foldFailsAfterPublishing fails the first copy of a published generation into the base tables, and
// answers every call after it as the store does.
type foldFailsAfterPublishing struct {
	record.Store
	published bool
	failed    bool
	// ended, where set, is closed when the test stops the refresher.
	ended <-chan struct{}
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
	if f.failed && f.ended != nil {
		// The pass that finds the copied rows gone runs in a transaction after the one that took the
		// last of them, and only that pass clears what is owed. A stop of the refresher between the
		// two fails that pass, as a cancelled context fails the next transaction's begin. The pause
		// holds that moment open, so a wait on the row count alone stops the refresher inside it.
		var left int
		if err := tx.QueryRow(ctx, `select count(*) from dispatch_recovery_rows`).Scan(&left); err != nil {
			return false, err
		}
		if left == 0 {
			select {
			case <-time.After(300 * time.Millisecond):
			case <-f.ended:
				return false, fmt.Errorf("the refresher of %s stopped before the pass that finds nothing left to copy", project)
			}
		}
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
	failing.ended = run.Done()
	// The poll reads on a connection of its own, outside the pool's fact gate, so it sees the count
	// the last pass committed while the refresher's next pass holds the gate.
	poll, err := pgx.ConnectConfig(t.Context(), w.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = poll.Close(context.Background()) }()
	rowsLeft := func() int {
		var n int
		if err := poll.QueryRow(t.Context(), `select count(*) from dispatch_recovery_rows`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	refreshed := make(chan struct{})
	go func() {
		defer close(refreshed)
		w.refreshRepositories(run)
	}()
	testwait.Eventually(t, "the refresher to copy what the failed fold left into the base tables and owe nothing more", func() bool {
		return rowsLeft() == 0 && !w.owesRecoveryReclaim()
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

// TestTheProductionBootTriesTheDiscardAgainAfterAFailure: the discard of a recovery generation the
// last run left preparing can fail for a moment. The owed reclaim cannot finish it, since a reclaim
// takes only published and discarded generations, and a discard by the generation's id later in the
// daemon's life could end a live staging: BeginDispatchRecovery adopts the preparing generation of
// the same listing. So the boot tries the discard again itself, as a boot step, before the daemon
// attaches. A planted trigger fails the first discard with a connection failure (08006) and counts
// each try in a sequence, which no rollback takes back, so the count shows two transactions and
// not one error swallowed. The control is a live generation of another project sharing the
// database: the boot leaves it preparing, with its row.
func TestTheProductionBootTriesTheDiscardAgainAfterAFailure(t *testing.T) {
	t.Parallel()
	const hidden = "CAPTURE-102"
	pool := isolatedOutboxPool(t)
	before := copyRuntime(t, pool, &copyBoard{}, 1)
	generation, err := before.stageRecoveryListing(t.Context(), []dispatch.IssueSummary{{Key: hidden, Status: "done", LastSeq: 7}})
	if err != nil {
		t.Fatal(err)
	}
	var live int64
	if err := pool.QueryRow(t.Context(), `insert into dispatch_recovery_generations (project, listing, state)
		values ('OTHER', 'live', 'preparing') returning id`).Scan(&live); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		fmt.Sprintf(`insert into dispatch_recovery_rows (generation, key, seq, status, parent, blockers, labels, rank, claimed_by, claim_seq)
			values (%d, 'OTHER-1', 3, 'todo', null, '{}', '{}', '', '', 0)`, live),
		`create sequence discard_tries`,
		`create function fail_the_first_discard() returns trigger language plpgsql as $$
		begin
			if nextval('discard_tries') = 1 then
				raise exception using errcode = '08006', message = 'the planted failure of the first discard';
			end if;
			return new;
		end
		$$`,
		fmt.Sprintf(`create trigger fail_the_first_discard before update on dispatch_recovery_generations
			for each row when (old.id = %d and new.state = 'discarded') execute function fail_the_first_discard()`, generation),
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}

	next := copyRuntime(t, pool, &copyBoard{listing: []map[string]any{
		boardSummary(hidden, "backlog", 8, nil, "A"),
	}}, 1)
	next.consumers = bootClaimConsumers(t, pool)
	next.taskIssues = &taskIssueQueue{work: next}
	if err := next.admitAtBoot(t.Context(), quietLogger(), admissionReconcileBound); err != nil {
		t.Fatal(err)
	}

	var left, tries int
	if err := pool.QueryRow(t.Context(), `select count(*) from dispatch_recovery_generations where id = $1`,
		generation).Scan(&left); err != nil || left != 0 {
		t.Fatalf("the production boot left %d interrupted generations after its first discard failed (%v), want none", left, err)
	}
	if err := pool.QueryRow(t.Context(), `select last_value from discard_tries`).Scan(&tries); err != nil || tries != 2 {
		t.Fatalf("the boot tried the discard %d times (%v), want 2: the failed try and the one that committed", tries, err)
	}
	var state string
	if err := pool.QueryRow(t.Context(), `select state from dispatch_recovery_generations where id = $1`, live).Scan(&state); err != nil || state != "preparing" {
		t.Fatalf("the live generation of another project is %q after the boot (%v), want preparing", state, err)
	}
	if err := pool.QueryRow(t.Context(), `select count(*) from dispatch_recovery_rows where generation = $1`, live).Scan(&left); err != nil || left != 1 {
		t.Fatalf("the live generation of another project holds %d rows after the boot (%v), want its one", left, err)
	}
}
