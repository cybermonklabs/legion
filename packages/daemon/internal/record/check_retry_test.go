package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A retry that waits on an issue's open production check is written under a share lock on the
// check's row (RetryOutboxAfterCheck), so the check's close and the retry come one after the
// other, never the close between the retry's read and its write. LEGION-1's check is open and its
// retention_end row is leased by a run that read the check open. While the check stands open the
// retry is due at the check's bound. While the retry's transaction is open, a close of the check,
// on a connection of its own, cannot take the lock its update of the check's row takes (nowait):
// the close waits for the retry. Once the check has closed, the retry reads it closed and is due at
// the backoff given in place of the bound.
func TestARetryThatWaitsOnACheckIsWrittenUnderTheChecksLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-1")
	opened := time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)
	bound, backoff := opened.Add(336*time.Hour), opened.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		must(t, records.PutProductionCheck(ctx, tx, ProductionCheck{Issue: issue.Key, Project: issue.Project, Tree: issue.Tree,
			Repo: "acme/widgets", Number: 42, MergeSHA: "merge", Role: claim.RoleImplementer, OpenedAt: opened, BoundAt: bound, Looks: 1}))
	})
	var id int64
	if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('retention_end', $1, '{"generation":3,"entry":1}'::jsonb, 0, $2, '') returning id`, issue.Key, opened).Scan(&id); err != nil {
		t.Fatalf("queue the retention end: %v", err)
	}
	lease := func() {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, `update outbox set lease_token = 'lease-1', lease_until = now() + interval '1 hour' where id = $1`, id); err != nil {
			t.Fatalf("lease the retention end: %v", err)
		}
	}
	retry := func(tx pgx.Tx) error {
		return records.RetryOutboxAfterCheck(ctx, tx, id, "lease-1", issue.Key, bound, backoff, "the retention waits on its check")
	}
	due := func() time.Time {
		t.Helper()
		var at time.Time
		if err := st.Pool().QueryRow(ctx, `select next_at from outbox where id = $1`, id).Scan(&at); err != nil {
			t.Fatalf("read the retention end: %v", err)
		}
		return at
	}

	lease()
	inTx(t, st, func(tx pgx.Tx) { must(t, retry(tx)) })
	if got := due(); !got.Equal(bound) {
		t.Fatalf("the retry while the check stands open is due at %s, want the check's bound %s", got, bound)
	}

	lease()
	tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the retry: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	must(t, retry(tx))
	closer, err := pgx.ConnectConfig(ctx, st.Pool().Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect the close: %v", err)
	}
	defer func() { _ = closer.Close(ctx) }()
	close := func() error {
		return pgx.BeginFunc(ctx, closer, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select 1 from production_checks where issue = $1 for no key update nowait`, issue.Key); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `update production_checks set closed_at = now(), outcome = 'recorded' where issue = $1`, issue.Key)
			return err
		})
	}
	var refusal *pgconn.PgError
	if err := close(); !errors.As(err, &refusal) || refusal.Code != "55P03" {
		t.Fatalf("the close of the check while the retry's transaction is open = %v, want it to wait for the check's row (55P03)", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retry: %v", err)
	}
	if err := close(); err != nil {
		t.Fatalf("the close of the check once the retry committed: %v", err)
	}

	lease()
	inTx(t, st, func(tx pgx.Tx) { must(t, retry(tx)) })
	if got := due(); !got.Equal(backoff) {
		t.Fatalf("the retry once the check closed is due at %s, want the backoff %s, not the bound", got, backoff)
	}
}
