package intake

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// streamPosition is where a durable consumer's message sits on the notification stream: the
// project whose consumer delivered it, that consumer, its stream sequence and the time JetStream
// stored it. openFailure says the message may have an open failure (consumerRun.mayHaveFailed),
// which the position's record deletes in the same transaction, so a fact that applies never
// leaves one behind.
type streamPosition struct {
	project     string
	consumer    string
	seq         uint64
	origin      record.IntakeOrigin
	time        time.Time
	openFailure bool
}

type streamPositionKey struct{}

// withStreamPosition is ctx carrying position, a delivery's stream position, for ApplyFact to
// record in the fact's transaction (recordStreamPosition). A delivery whose metadata did not parse
// has no position (nil) and carries none.
func withStreamPosition(ctx context.Context, position *streamPosition) context.Context {
	if position == nil {
		return ctx
	}
	return context.WithValue(ctx, streamPositionKey{}, *position)
}

type dispatchMarkKey struct{}

// WithDispatchMark is ctx carrying the event_id of id, an event in Dispatch's feed, as its live
// delivery names it (DispatchEventID), for ApplyFact to mark processed under source dispatch in
// the fact's own transaction, after the fact's own mark (record.Postgres.MarkProcessed), so a
// later live delivery of that event is a duplicate. It is for the boot's catch-up, which applies a
// fact under a mark of its own, and only for a fact the live path applies with no preparation.
func WithDispatchMark(ctx context.Context, id int64) context.Context {
	return context.WithValue(ctx, dispatchMarkKey{}, DispatchEventID(id))
}

// recordStreamPosition records the stream position ctx carries (withStreamPosition), in tx, so it
// commits with the fact or not at all. A context with no position (a fact from the API or
// supervision) records nothing.
func recordStreamPosition(ctx context.Context, tx pgx.Tx) error {
	position, ok := ctx.Value(streamPositionKey{}).(streamPosition)
	if !ok {
		return nil
	}
	return position.record(ctx, tx)
}

// record clears a delivery's open failure in the fact transaction, when one may exist.
func (p streamPosition) record(ctx context.Context, tx pgx.Tx) error {
	if !p.openFailure {
		return nil
	}
	_, err := record.NewStore().ClearIntakeFailure(ctx, tx, p.project, p.consumer, p.origin, p.seq, p.time)
	return err
}

// clearFailure deletes, in a transaction of its own, the open failure of p's message where it may
// have one, the statement record runs in a fact's transaction. It is for a message acknowledged
// with no fact's transaction whose open failure must be gone before the acknowledgement: a
// Dispatch fact Dispatch does not store (dropNotStored). No position (a replay, or a delivery
// whose metadata did not parse) deletes nothing.
func (p *streamPosition) clearFailure(ctx context.Context, pool store.TxPool) error {
	if p == nil || !p.openFailure {
		return nil
	}
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := record.NewStore().ClearIntakeFailure(ctx, tx, p.project, p.consumer, p.origin, p.seq, p.time)
		return err
	})
}

func writeTyped(ctx context.Context, pool store.TxPool, fn func(context.Context, pg.Tx) error) error {
	return store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, pg.FromRaw(tx, pg.ClassFacts))
	})
}

func readTyped(ctx context.Context, pool store.TxPool, fn func(context.Context, pg.Tx) error) error {
	return store.TransactWith(pg.InClass(ctx, pg.ClassFacts), pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return fn(ctx, pg.FromRaw(tx, pg.ClassFacts))
	})
}
func storeRepairFailure(ctx context.Context, c *Consumers, message record.IntakeMessage, attempt int, cause error, now time.Time, failure *record.IntakeFailure, giveUp *bool) error {
	return store.Transact(ctx, c.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		*failure, err = record.NewStore().NoteFailure(ctx, tx, message, attempt, cause.Error(), now)
		if err != nil {
			return err
		}
		if failure.GivenUp() {
			*giveUp = true
			return nil
		}
		if !giveUpDue(uint64(attempt), failure.FirstFailedAt, now, c.spec) {
			return nil
		}
		run := consumerRun{spec: c.spec}
		if err := run.giveUpOpen(ctx, tx, nil, failure.ID, record.GiveUpBound, cause.Error(), now); err != nil {
			return err
		}
		*giveUp = true
		return nil
	})
}
