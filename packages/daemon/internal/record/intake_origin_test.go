package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestBulkGiveUpSelectorsTakeOnlyStreamRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	stream := giveUpAt(t, st, failingMessage("LEGION", 500), now)
	var repairID int64
	inTx(t, st, func(tx pgx.Tx) {
		err := tx.QueryRow(ctx, `insert into intake_failures
			(project, consumer, origin, subject, stream_seq, stored_at, payload, first_failed_at,
			 updated_at, deliveries, last_error, given_up_at, give_up_reason)
			values ($1, $2, 'repair', $3, 40, $4, $5, $4, $4, 2, 'failed', $4, 'bound') returning id`,
			"LEGION", stream.Consumer, []byte("dispatch-log:40"), now, []byte(`{}`)).Scan(&repairID)
		must(t, err)
	})
	selector := IntakeSelector{Consumer: stream.Consumer, ThroughSeq: 1000}
	inTx(t, st, func(tx pgx.Tx) {
		listed, err := NewStore().OpenIntakeGiveUps(ctx, tx, "LEGION", 10)
		must(t, err)
		if len(listed.Consumers) != 1 || listed.Consumers[0].Open != 1 || listed.Consumers[0].NewestSeq != 500 || len(listed.Newest) != 2 {
			t.Fatalf("open give-ups = %+v, want one stream count through 500 and both records listed", listed)
		}
		claim, err := NewStore().ClaimIntakeReplay(ctx, tx, "LEGION", selector, 10, time.Minute, now.Add(time.Second))
		must(t, err)
		if len(claim.Records) != 1 || claim.Records[0].ID != stream.ID || claim.Unclaimed != 0 {
			t.Fatalf("bulk replay = %+v, want only stream record %d, no unclaimed", claim, stream.ID)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		_, err := NewStore().FailIntakeReplay(ctx, tx, "LEGION", stream.ID, "released", now.Add(2*time.Second))
		must(t, err)
		ids, err := NewStore().DiscardIntakeGiveUps(ctx, tx, "LEGION", selector, "operator", "test", time.Minute, now.Add(3*time.Second))
		must(t, err)
		if len(ids) != 1 || ids[0] != stream.ID {
			t.Fatalf("bulk discard = %v, want only stream record %d", ids, stream.ID)
		}
		claimed, err := NewStore().ClaimIntakeReplay(ctx, tx, "LEGION", IntakeSelector{ID: repairID}, 10, time.Minute, now.Add(4*time.Second))
		must(t, err)
		if len(claimed.Records) != 1 || claimed.Records[0].ID != repairID {
			t.Fatalf("id replay = %+v, want repair record %d", claimed, repairID)
		}
	})
}
