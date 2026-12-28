package intake

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type OwnWrite struct {
	Asker            record.OwnWriteAsker
	RetakesSameWrite bool
	Send             func(row record.OwnWriteAsker, recorded bool) (neverLands bool, err error)
	DropFailed       func(row record.OwnWriteAsker, err error)
}

var ErrOwnWriteUnrecorded = errors.New("could not record the row of the status write")

type OwnWriteHeld struct{ Held record.OwnWriteAsker }

func (e *OwnWriteHeld) Error() string {
	return fmt.Sprintf("the status write of %s to %s at sequence %d, for %s, holds that reading and may still land",
		e.Held.Issue, e.Held.Status, e.Held.ReadingSeq, cmp.Or(e.Held.Person, string(e.Held.Requester), "the daemon itself"))
}

func WriteOwnStatus(ctx context.Context, pool *store.Pool, records record.Store, write OwnWrite) error {
	var inFlight *store.InFlight
	if pool != nil {
		inFlight = pool.InFlight()
	}
	defer inFlight.Begin(write.Asker.Operation)()
	row, recorded := write.Asker, true
	if pool != nil {
		if err := store.TransactWith(ctx, pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(ctx context.Context, tx pgx.Tx) error {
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

func FenceOwnWrite(ctx context.Context, client dispatch.Client, held record.OwnWriteAsker) error {
	if err := client.PostComment(ctx, held.Issue, held.Fence(), ""); err != nil {
		return fmt.Errorf("post the fence of the unsettled status write of %s to %s at sequence %d: %w", held.Issue, held.Status, held.ReadingSeq, err)
	}
	return nil
}
