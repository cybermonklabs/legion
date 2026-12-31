package intake

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func intakeRecords(t *testing.T, pool *pgxpool.Pool) []record.IntakeFailure {
	t.Helper()
	records, err := readIntakeRecords(context.Background(), pool)
	if err != nil {
		t.Fatalf("read intake_failures: %v", err)
	}
	return records
}

func readIntakeRecords(ctx context.Context, pool *pgxpool.Pool) ([]record.IntakeFailure, error) {
	var records []record.IntakeFailure
	err := pgx.BeginTxFunc(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var err error
		records, err = record.NewStore().IntakeRecords(ctx, tx)
		return err
	})
	return records, err
}

func intakeRecordOf(t *testing.T, pool *pgxpool.Pool, consumer string, seq uint64) (record.IntakeFailure, bool) {
	t.Helper()
	for _, f := range intakeRecords(t, pool) {
		if f.Consumer == consumer && f.StreamSeq == seq {
			return f, true
		}
	}
	return record.IntakeFailure{}, false
}

func waitGivenUp(t *testing.T, pool *pgxpool.Pool, consumer string, seq uint64) record.IntakeFailure {
	t.Helper()
	bound := testwait.Bounded(t, 10*time.Second, testwait.Margin())
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	var given record.IntakeFailure
	testwait.WithinPolling(t, bound, testwait.Poll, fmt.Sprintf("the give-up record of %s's message %d within %s", consumer, seq, bound), func() bool {
		records, err := readIntakeRecords(ctx, pool)
		if err != nil && ctx.Err() == nil {
			t.Fatalf("read intake_failures: %v", err)
		}
		for _, f := range records {
			if f.Consumer == consumer && f.StreamSeq == seq && f.GivenUp() {
				given = f
				return true
			}
		}
		return false
	})
	return given
}

func committedGiveUp(ctx context.Context, pool *pgxpool.Pool, consumer string, seq uint64) (bool, error) {
	var given bool
	err := pool.QueryRow(ctx, `select exists (select 1 from intake_failures
		where consumer = $1 and stream_seq = $2 and given_up_at is not null)`, consumer, int64(seq)).Scan(&given)
	return given, err
}

type failingRecordPool struct {
	store.TxPool
	refuse, refuseCommit, refuseNextCommit atomic.Bool
	refused, commitsRefused                atomic.Int32
}

var errRecordRefused = errors.New("the test refuses the intake's record")

func (p *failingRecordPool) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.TxPool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &failingRecordTx{Tx: tx, pool: p}, nil
}

func (p *failingRecordPool) Project() string { return pg.ProjectOf(p.TxPool) }

func (p *failingRecordPool) refuses(sql string) bool {
	if !strings.Contains(sql, "intake_failures") || !p.refuse.Load() {
		return false
	}
	p.refused.Add(1)
	return true
}

type failingRecordTx struct {
	pgx.Tx
	pool     *failingRecordPool
	recorded bool
}

func (tx *failingRecordTx) Unwrap() pgx.Tx { return tx.Tx }

// writesIntakeRecord matches a statement that writes intake_failures. A commit refusal is of a
// transaction that wrote the record: a read of the open give-ups, as a Dispatch issue event takes
// before it applies, commits nothing a refusal could test.
var writesIntakeRecord = regexp.MustCompile(`(?i)\b(insert\s+into|update|delete\s+from)\s+intake_failures\b`)

func (tx *failingRecordTx) note(sql string) bool {
	if writesIntakeRecord.MatchString(sql) {
		tx.recorded = true
	}
	return tx.pool.refuses(sql)
}

func (tx *failingRecordTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if tx.note(sql) {
		return pgconn.CommandTag{}, errRecordRefused
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

func (tx *failingRecordTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if tx.note(sql) {
		return nil, errRecordRefused
	}
	return tx.Tx.Query(ctx, sql, args...)
}

func (tx *failingRecordTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if tx.note(sql) {
		return refusedRow{}
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func (tx *failingRecordTx) Commit(ctx context.Context) error {
	if tx.recorded && (tx.pool.refuseCommit.Load() || tx.pool.refuseNextCommit.CompareAndSwap(true, false)) {
		tx.pool.commitsRefused.Add(1)
		_ = tx.Tx.Rollback(ctx)
		return errRecordRefused
	}
	return tx.Tx.Commit(ctx)
}

type refusedRow struct{}

func (refusedRow) Scan(...any) error { return errRecordRefused }
