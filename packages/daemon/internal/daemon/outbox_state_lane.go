package daemon

import (
	"context"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

// This file holds the wait for the project's state lane (awaitStateLane): the daemon's answer to a
// snapshot request (state_snapshot.go) and the state route's observed view (api.Options.StateLane)
// each hold a body back until the lane has published, or dropped as refused, every state row at
// or below the body's sequence, so no body reaches Dispatch ahead of a move it covers.

// stateLaneWake is how a wait for the state lane hears that the lane moved: ran is made by the
// first wait that asks for it after a settle (stateLaneRuns), and closed and set to nil at the
// next settle of a state row's run (stateLaneRan), so each wait that took it wakes; mu guards it.
type stateLaneWake struct {
	mu  sync.Mutex
	ran chan struct{}
}

// awaitStateLane returns once the project's state lane has published, or dropped as refused, every
// state row at or below seq (record.Store.StateUnpublished), telling waits the lowest row still
// unpublished each time that row changes, where it has to wait at all, so a caller that gives up
// names the row the lane holds then. It reads the outbox again each time a state row's run settles
// (stateLaneRan), not on a timer: only a settle moves the lane, and it takes the channel before
// each read, so a settle that commits after the read still wakes it. A ctx that ends once it has
// seen a row unpublished, during its wait or a read of the outbox, is a stateLaneBehind naming the
// lowest such row.
func (r *outbox) awaitStateLane(ctx context.Context, seq int64, waits func(unpublished int64)) error {
	var told int64
	for {
		ran := r.stateLaneRuns()
		var lowest int64
		var unpublished bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			lowest, unpublished, err = r.records.StateUnpublished(ctx, tx, r.dispatchProject)
			return err
		}); err != nil {
			err = fmt.Errorf("read the state lane of %s: %w", r.dispatchProject, err)
			if told > 0 && ctx.Err() != nil {
				return &stateLaneBehind{row: told, seq: seq, cause: err}
			}
			return err
		}
		if !unpublished || lowest > seq {
			return nil
		}
		if lowest != told {
			told = lowest
			waits(lowest)
		}
		select {
		case <-ran:
		case <-ctx.Done():
			return &stateLaneBehind{row: lowest, seq: seq, cause: ctx.Err()}
		}
	}
}

// stateLaneBehind is a wait for the state lane (awaitStateLane) whose ctx ended while the lane
// still held state row row, at or below sequence seq, with cause, ctx's end or the read of the
// outbox it cut short. Its reason names the row and holds no text of the cause, so a snapshot
// answer publishes it as the answer's error (stateSnapshots.transfer).
type stateLaneBehind struct {
	row, seq int64
	cause    error
}

func (e *stateLaneBehind) reason() string {
	return fmt.Sprintf("the state lane has not published state row %d, at or below sequence %d", e.row, e.seq)
}

func (e *stateLaneBehind) Error() string { return e.reason() + ": " + e.cause.Error() }

func (e *stateLaneBehind) Unwrap() error { return e.cause }

// stateLaneRuns is a channel closed at the first settle of a state row after this call
// (stateLaneRan).
func (r *outbox) stateLaneRuns() <-chan struct{} {
	r.stateWake.mu.Lock()
	defer r.stateWake.mu.Unlock()
	if r.stateWake.ran == nil {
		r.stateWake.ran = make(chan struct{})
	}
	return r.stateWake.ran
}

// stateLaneRan wakes every wait for the state lane (awaitStateLane): a state row's run has settled,
// published, dropped or put back on its backoff.
func (r *outbox) stateLaneRan() {
	r.stateWake.mu.Lock()
	defer r.stateWake.mu.Unlock()
	if r.stateWake.ran != nil {
		close(r.stateWake.ran)
		r.stateWake.ran = nil
	}
}
