package testdb

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

type TxPool interface {
	BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error)
}

func CancelAfterScan(pool TxPool, match string, cancel context.CancelFunc) *ScanCancel {
	return &ScanCancel{pool: pool, match: match, cancel: cancel}
}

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

func (p *ScanCancel) Commits() int {
	return int(p.commits.Load())
}

func (p *ScanCancel) Project() string {
	if named, ok := p.pool.(interface{ Project() string }); ok {
		return named.Project()
	}
	return ""
}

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
