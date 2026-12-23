package main

import (
	"context"
	"io"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestASeedBatchTakesAtMostTheNameLockCap: an issue's insert holds issueNameLocks exclusive name
// locks until its transaction commits, and a document's insert documentNameLocks, as pg_locks reads
// them on the writing connection; at those counts a batch of the seed's issues and a batch of its
// documents each hold at most seedNameLocks; and 1,001 issues split into batches of 500, 500 and 1,
// at the cap.
func TestASeedBatchTakesAtMostTheNameLockCap(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('CAP', 'Cap', 'alice')`); err != nil {
		t.Fatalf("make project CAP: %v", err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	held := func(after string) int {
		t.Helper()
		var count int
		if err := tx.QueryRow(ctx, `select count(*) from pg_locks
			where locktype = 'advisory' and pid = pg_backend_pid() and mode = 'ExclusiveLock'
				and classid = (hashtext('dispatch-item-name')::bigint & 4294967295)::oid`).Scan(&count); err != nil {
			t.Fatalf("%s: read the name locks the transaction holds: %v", after, err)
		}
		return count
	}
	if _, err := tx.Exec(ctx, `insert into issues (key, project_key, number, title, created_by, rank)
		select 'CAP-' || g, 'CAP', g, 'Capped', '{"kind":"user","id":"alice"}', 'U' || lpad(g::text, 4, '0')
		from generate_series(1, 3) g`); err != nil {
		t.Fatalf("write three issues: %v", err)
	}
	if got, want := held("after three issues"), 3*issueNameLocks; got != want {
		t.Errorf("three issues' inserts hold %d exclusive name locks, want %d (issueNameLocks %d each)", got, want, issueNameLocks)
	}
	if _, err := tx.Exec(ctx, `insert into artifacts (project_key, slug, name, kind, created_by)
		values ('CAP', 'one', 'one', 'doc', '{"kind":"user","id":"alice"}'), ('CAP', 'two', 'two', 'doc', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatalf("write two documents: %v", err)
	}
	if got, want := held("after two documents"), 3*issueNameLocks+2*documentNameLocks; got != want {
		t.Errorf("three issues' and two documents' inserts hold %d exclusive name locks, want %d (documentNameLocks %d each)", got, want, documentNameLocks)
	}
	issueBatch, documentBatch := nameLockBatch(batchRows, issueNameLocks), nameLockBatch(batchDocuments, documentNameLocks)
	if issueBatch*issueNameLocks > seedNameLocks || documentBatch*documentNameLocks > seedNameLocks {
		t.Errorf("a batch of %d issues holds %d name locks and one of %d documents %d, where the cap is %d",
			issueBatch, issueBatch*issueNameLocks, documentBatch, documentBatch*documentNameLocks, seedNameLocks)
	}
	run := seedRun{database: database, out: io.Discard}
	var got [][2]int
	if err := run.inBatches(ctx, "issues", 1001, issueBatch, func(_ context.Context, _ pgx.Tx, from, to int) error {
		got = append(got, [2]int{from, to})
		return nil
	}); err != nil {
		t.Fatalf("split 1,001 issues into transactions: %v", err)
	}
	if want := [][2]int{{0, 500}, {500, 1000}, {1000, 1001}}; !slices.Equal(got, want) {
		t.Errorf("1,001 issues split into the batches %v, want %v", got, want)
	}
}
