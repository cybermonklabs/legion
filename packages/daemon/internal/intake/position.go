package intake

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type streamPosition struct {
	project     string
	consumer    string
	physical    string
	seq         uint64
	time        time.Time
	openFailure bool
}

type streamPositionKey struct{}

func withStreamPosition(ctx context.Context, position *streamPosition) context.Context {
	if position == nil {
		return ctx
	}
	return context.WithValue(ctx, streamPositionKey{}, *position)
}

type dispatchMarkKey struct{}

func WithDispatchMark(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, dispatchMarkKey{}, DispatchEventID(id))
}

func recordStreamPosition(ctx context.Context, tx pgx.Tx) error {
	position, ok := ctx.Value(streamPositionKey{}).(streamPosition)
	if !ok {
		return nil
	}
	return position.record(ctx, tx)
}

func (p streamPosition) record(ctx context.Context, tx pgx.Tx) error {
	if err := record.RecordStreamPosition(ctx, tx, p.consumer, p.seq, p.time); err != nil {
		return fmt.Errorf("record the position of durable consumer %s at stream sequence %d: %w", p.consumer, p.seq, err)
	}
	if p.physical != "" && p.physical != p.consumer {
		if err := record.RecordStreamPosition(ctx, tx, p.physical, p.seq, p.time); err != nil {
			return err
		}
	}
	if !p.openFailure {
		return nil
	}
	_, err := record.NewStore().ClearIntakeFailure(ctx, tx, p.project, p.consumer, p.seq, p.time)
	return err
}

func (p *streamPosition) clearFailure(ctx context.Context, pool store.TxPool) error {
	if p == nil || !p.openFailure {
		return nil
	}
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().ClearIntakeFailure(ctx, tx, p.project, p.consumer, p.seq, p.time)
		return err
	})
}

func storedStreamTime(ctx context.Context, pool store.TxPool, consumer string) (time.Time, bool, error) {
	var at time.Time
	err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		at, err = record.StoredStreamPosition(ctx, tx, consumer)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the stored position of durable consumer %s: %w", consumer, err)
	}
	return at, true, nil
}
