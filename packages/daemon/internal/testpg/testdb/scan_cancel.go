package testdb

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// TxPool is what ScanCancel wraps: the daemon's guarded pool or a pgx pool.
type TxPool interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

// CancelAfterScan is pool, whose transactions call cancel right after the first row they read with
// QueryRow for SQL containing match has been scanned: a cancel that lands between two statements of
// the transaction's owner. Its transactions count the Commit calls they receive.
//
// The wrapped row's Scan runs the real scan first, and calls cancel only when that scan returned
// nil. Commits counts every Commit call that reaches a transaction of the wrapper, whatever its
// result.
func CancelAfterScan(pool TxPool, match string, cancel context.CancelFunc) *ScanCancel {
	return &ScanCancel{pool: pool, match: match, cancel: cancel}
}

// ScanCancel is CancelAfterScan's pool.
type ScanCancel struct {
	pool    TxPool
	match   string
	cancel  context.CancelFunc
	commits atomic.Int64
}

func (p *ScanCancel) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.pool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &scanCancelTx{Tx: tx, pool: p}, nil
}

// Commits is how many Commit calls the wrapper's transactions have received.
func (p *ScanCancel) Commits() int {
	return int(p.commits.Load())
}

// Project is the project whose barrier the wrapped pool's transactions take (store.Pool.Project),
// or "" for a pool that names none: the transaction layer reads it through the pool it is handed.
// It is pg.ProjectOf's rule, written here because pg's own tests import this package.
func (p *ScanCancel) Project() string {
	if named, ok := p.pool.(interface{ Project() string }); ok {
		return named.Project()
	}
	return ""
}

// scanCancelTx is a transaction of ScanCancel: once is what calls cancel, at most once.
type scanCancelTx struct {
	pgx.Tx
	pool *ScanCancel
	once sync.Once
}

func (tx *scanCancelTx) Unwrap() pgx.Tx { return tx.Tx }

func (tx *scanCancelTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	row := tx.Tx.QueryRow(ctx, sql, args...)
	if !strings.Contains(sql, tx.pool.match) {
		return row
	}
	return scanCancelRow{Row: row, tx: tx}
}

func (tx *scanCancelTx) Commit(ctx context.Context) error {
	tx.pool.commits.Add(1)
	return tx.Tx.Commit(ctx)
}

// scanCancelRow is a row of SQL containing the match: its transaction's cancel follows the first
// of them that scans.
type scanCancelRow struct {
	pgx.Row
	tx *scanCancelTx
}

func (row scanCancelRow) Scan(dest ...any) error {
	if err := row.Row.Scan(dest...); err != nil {
		return err
	}
	row.tx.once.Do(row.tx.pool.cancel)
	return nil
}
