package speckit

import (
	"context"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	RelatedCommonShare = 10

	RelatedCountBound = 500 * time.Millisecond
)

type RelatedTermReader interface {
	wirekit.Queryer
	Begin(ctx context.Context) (pgx.Tx, error)
}

type RelatedTermCounts struct {
	Items int            `json:"-" dispatch:"private"`
	Df    map[string]int `json:"-" dispatch:"private"`
	Cut   bool           `json:"-" dispatch:"private"`
}

func ReadWithin(ctx context.Context, q RelatedTermReader, limit time.Duration, read func(tx pgx.Tx) error) (cut bool, err error) {
	tx, err := q.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(limit)); err != nil {
		return false, err
	}
	err = read(tx)
	if ctx.Err() == nil && store.ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		return true, nil
	}
	return false, err
}
