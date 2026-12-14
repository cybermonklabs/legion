package intake

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// OwnWrite is one of the daemon's status writes fenced on a reading, as WriteOwnStatus makes it:
// a route's write for its caller (api's sendOwnWrite), an acceptance's request (api's
// sendAcceptance), or an outbox row's write (the daemon's outbox ownWrite).
type OwnWrite struct {
	// Asker is the write's row: its issue, reading, status, who asked and its operation.
	Asker record.OwnWriteAsker
	// RetakesSameWrite sends the write again under a row of the same write that already holds the
	// reading (record.OwnWriteAsker.SameWrite: its status and who asked, and for a writer that names
	// no asker, its operation), as a route's repeated call and an outbox row's next attempt do.
	// Without it any row at the reading holds the write.
	RetakesSameWrite bool
	// Send makes the write under row, the row that holds the reading, which this call recorded
	// where recorded is true. It answers whether the write never lands, which deletes the row, since
	// no event of the write comes to take it: Dispatch's answer that settles it, or a write Send
	// never sent (an acceptance whose set-back could not be queued).
	Send func(row record.OwnWriteAsker, recorded bool) (neverLands bool, err error)
	// DropFailed is told a delete of row that failed. The row stands for the issue's next event
	// past the reading, which takes it, and the write's answer is answered all the same.
	DropFailed func(row record.OwnWriteAsker, err error)
}

// ErrOwnWriteUnrecorded is WriteOwnStatus's answer, wrapped with the cause, where it could not
// record the write's row: nothing was sent.
var ErrOwnWriteUnrecorded = errors.New("could not record the row of the status write")

// OwnWriteHeld is WriteOwnStatus's answer where another write's row holds the reading (Held): a
// write that may still land, whose asker no other write may take, so nothing was sent. A held row
// with no issue is one another transaction recorded while this write's insert waited on it
// (record.Store.RecordOwnWriteAsker), which names nothing to fence.
type OwnWriteHeld struct{ Held record.OwnWriteAsker }

func (e *OwnWriteHeld) Error() string {
	if e.Held.Issue == "" {
		return "another status write was recorded at that reading beside this one, and may still land"
	}
	return fmt.Sprintf("the status write of %s to %s at sequence %d, for %s, holds that reading and may still land",
		e.Held.Issue, e.Held.Status, e.Held.ReadingSeq, cmp.Or(e.Held.Person, string(e.Held.Requester), "the daemon itself"))
}

// WriteOwnStatus makes write by the protocol each of the daemon's fenced status writes follows. The
// write is in flight in this daemon's registry (store.InFlight) from before its row is recorded
// until WriteOwnStatus returns, after any delete of its row, so an event of its issue that would
// take its asker waits for its answer. Its row is recorded in a transaction of its own that commits
// before the write goes (record.Store.RecordOwnWriteAsker), so the write's event takes no asker
// another writer recorded below it. Send's answer that the write never lands deletes the row
// (record.Store.DropOwnWriteAsker); every other answer keeps it for the write's event. A nil pool
// (a test's server) records and tracks nothing and sends the write as recorded.
func WriteOwnStatus(ctx context.Context, pool *store.Pool, records record.Store, write OwnWrite) error {
	var inFlight *store.InFlight
	if pool != nil {
		inFlight = pool.InFlight()
	}
	defer inFlight.Begin(write.Asker.Operation)()
	row, recorded := write.Asker, true
	if pool != nil {
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			row, recorded, err = records.RecordOwnWriteAsker(ctx, tx, write.Asker)
			return err
		}); err != nil {
			return fmt.Errorf("%w of %s at sequence %d: %w", ErrOwnWriteUnrecorded, write.Asker.Issue, write.Asker.ReadingSeq, err)
		}
	}
	if !recorded {
		if !write.RetakesSameWrite || !row.SameWrite(write.Asker) {
			return &OwnWriteHeld{Held: row}
		}
		defer inFlight.Begin(row.Operation)()
	}
	neverLands, err := write.Send(row, recorded)
	if neverLands && pool != nil {
		if dropErr := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.DropOwnWriteAsker(ctx, tx, row)
		}); dropErr != nil && write.DropFailed != nil {
			write.DropFailed(row, dropErr)
		}
	}
	return err
}

// FenceOwnWrite posts held's fence on its issue (record.OwnWriteAsker.Fence): held is a status
// write whose row holds the reading another of the daemon's writes is due at, and which has not
// settled, so after the fence it has landed or never will, and the issue's next reading is past
// it. A held row that names no issue names nothing to fence.
func FenceOwnWrite(ctx context.Context, client dispatch.Client, held record.OwnWriteAsker) error {
	if held.Issue == "" {
		return nil
	}
	if err := client.PostMessage(ctx, held.Issue, held.Fence(), ""); err != nil {
		return fmt.Errorf("post the fence of the unsettled status write of %s to %s at sequence %d: %w", held.Issue, held.Status, held.ReadingSeq, err)
	}
	return nil
}
