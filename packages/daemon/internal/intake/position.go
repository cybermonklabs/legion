package intake

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// streamPosition is where a durable consumer's message sits on the notification stream, or where
// a repair's event sits in Dispatch's global log (origin record.IntakeOriginRepair, seq the event's
// id and time its creation): the project, the consumer's logical name (logicalConsumer), its sequence
// and the time it was stored. openFailure says the message may have an open failure
// (consumerRun.mayHaveFailed), which a fact's transaction deletes (clearOpenFailureIn), so a fact
// that applies never leaves one behind.
type streamPosition struct {
	project     string
	consumer    string
	seq         uint64
	origin      record.IntakeOrigin
	time        time.Time
	openFailure bool
}

type streamPositionKey struct{}

// withStreamPosition is ctx carrying position, a delivery's stream position, for ApplyFact to clear
// the delivery's open failure in the fact's transaction (clearOpenFailureIn). A delivery whose
// metadata did not parse has no position (nil) and carries none.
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

// clearOpenFailureIn deletes, in tx, the open failure of the delivery whose position ctx carries
// (withStreamPosition), so the delete commits with the fact or not at all. A context with no
// position (a fact from the API or supervision) deletes nothing.
func clearOpenFailureIn(ctx context.Context, tx pgx.Tx) error {
	position, ok := ctx.Value(streamPositionKey{}).(streamPosition)
	if !ok {
		return nil
	}
	return position.clearIn(ctx, tx)
}

// clearIn deletes p's open failure in tx, when one may exist.
func (p streamPosition) clearIn(ctx context.Context, tx pgx.Tx) error {
	if !p.openFailure {
		return nil
	}
	_, err := record.NewStore().ClearIntakeFailure(ctx, tx, p.project, p.consumer, p.origin, p.seq, p.time)
	return err
}

// clearFailure deletes, in a transaction of its own, the open failure of p's message where it may
// have one, the statement clearIn runs in a fact's transaction. It is for a message acknowledged
// with no fact's transaction whose open failure must be gone before the acknowledgement: a
// Dispatch fact Dispatch does not store (dropNotStored). No position (a replay, or a delivery
// whose metadata did not parse) deletes nothing.
func (p *streamPosition) clearFailure(ctx context.Context, pool store.TxPool) error {
	if p == nil || !p.openFailure {
		return nil
	}
	return store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return p.clearIn(ctx, tx)
	})
}

// typedPool is pool's typed layer (pg.Pool), which opens the transactions an intake epoch's record
// is read and written in. The daemon's pool has one (store.Pool.PG); a raw pgx pool, which is a
// TxPool too, has none, and pg.FromRaw refuses each statement of a transaction such a pool opens.
func typedPool(pool store.TxPool) (*pg.Pool, error) {
	if typed, ok := pool.(interface{ PG() *pg.Pool }); ok && typed.PG() != nil {
		return typed.PG(), nil
	}
	return nil, errors.New("the intake's pool has no typed transactions: it is not the daemon's pool")
}

// writeTyped runs fn in one read-write transaction of the facts connection class (pg.Pool.Write).
func writeTyped(ctx context.Context, pool store.TxPool, fn func(context.Context, pg.Tx) error) error {
	typed, err := typedPool(pool)
	if err != nil {
		return err
	}
	return typed.Write(pg.InClass(ctx, pg.ClassFacts), fn)
}

// readTyped runs fn in one read-only transaction of the facts connection class (pg.Pool.Read).
func readTyped(ctx context.Context, pool store.TxPool, fn func(context.Context, pg.Tx) error) error {
	typed, err := typedPool(pool)
	if err != nil {
		return err
	}
	return typed.Read(pg.InClass(ctx, pg.ClassFacts), pg.ReadCommitted, fn)
}
