package intake

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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

// ReadOwnWriteFence proves the next issue event fences the write that already committed at after.
func ReadOwnWriteFence(ctx context.Context, read func(context.Context, string, int64) (dispatch.EventPage, error), asker record.OwnWriteAsker, after int64) (bool, error) {
	page, err := read(ctx, asker.Issue, after)
	if err != nil {
		return false, err
	}
	if len(page.Events) != 1 {
		return false, nil
	}
	var event dispatchEvent
	if err := json.Unmarshal(page.Events[0], &event); err != nil {
		return false, err
	}
	if event.ID <= 0 || event.IssueKey != asker.Issue || event.Seq != after+1 || event.Type != "comment.created" ||
		!event.daemonActor() || !event.Actor.Proven {
		return false, nil
	}
	var comment struct {
		Body          string `json:"body"`
		BodyTruncated bool   `json:"body_truncated"`
	}
	if err := json.Unmarshal(event.Payload, &comment); err != nil {
		return false, err
	}
	return !comment.BodyTruncated && comment.Body == asker.Fence(), nil
}
