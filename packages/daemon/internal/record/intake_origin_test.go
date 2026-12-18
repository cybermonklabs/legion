package record

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestBulkGiveUpSelectorsTakeOnlyStreamRecords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	stream := giveUpAt(t, st, failingMessage("LEGION", 500), now)
	repairID := repairGiveUp(t, st, stream.Consumer, 40, now)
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

// repairGiveUp records a repair's give-up of Dispatch event id for consumer, given up at at, and
// answers its id.
func repairGiveUp(t *testing.T, st *store.Store, consumer string, id int64, at time.Time) int64 {
	t.Helper()
	var repairID int64
	inTx(t, st, func(tx pgx.Tx) {
		err := tx.QueryRow(context.Background(), `insert into intake_failures
			(project, consumer, origin, subject, stream_seq, stored_at, payload, first_failed_at,
			 updated_at, deliveries, last_error, given_up_at, give_up_reason)
			values ($1, $2, 'repair', $3, $4, $5, $6, $5, $5, 2, 'failed', $5, 'bound') returning id`,
			"LEGION", consumer, []byte(fmt.Sprintf("dispatch-log:%d", id)), id, at, []byte(`{}`)).Scan(&repairID)
		must(t, err)
	})
	return repairID
}

// Every open give-up the state lists is counted under its consumer: a stream record in Consumers,
// whose count and newest sequence are what a bulk replay or discard takes, and a repair record in
// Repairs, replayed or discarded by its id. A consumer with only repair records has no stream
// count, and one with both is in each list.
func TestEveryOpenGiveUpTheStateListsIsCounted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	stream := giveUpAt(t, st, failingMessage("LEGION", 500), now)
	repairGiveUp(t, st, stream.Consumer, 40, now.Add(time.Second))
	const repairOnly = "legion-go-LEGION-wake"
	repairGiveUp(t, st, repairOnly, 41, now.Add(2*time.Second))
	repairGiveUp(t, st, repairOnly, 42, now.Add(3*time.Second))
	inTx(t, st, func(tx pgx.Tx) {
		listed, err := NewStore().OpenIntakeGiveUps(ctx, tx, "LEGION", 10)
		must(t, err)
		if len(listed.Newest) != 4 {
			t.Fatalf("listed %d open give-ups, want all four", len(listed.Newest))
		}
		counted := map[string]int{}
		for _, count := range listed.Consumers {
			counted[count.Consumer+" stream"] += count.Open
		}
		for _, count := range listed.Repairs {
			counted[count.Consumer+" repair"] += count.Open
		}
		listedBy := map[string]int{}
		for _, record := range listed.Newest {
			listedBy[record.Consumer+" "+string(record.Origin)]++
		}
		if !reflect.DeepEqual(counted, listedBy) {
			t.Fatalf("counted %v, but the state lists %v: a repair give-up listed but not counted", counted, listedBy)
		}
		wantStream := []IntakeGiveUpCount{{Consumer: stream.Consumer, Open: 1, NewestSeq: 500}}
		wantRepairs := []IntakeRepairGiveUpCount{{Consumer: stream.Consumer, Open: 1}, {Consumer: repairOnly, Open: 2}}
		if !reflect.DeepEqual(listed.Consumers, wantStream) || !reflect.DeepEqual(listed.Repairs, wantRepairs) {
			t.Fatalf("counts = %+v and repairs %+v, want %+v and %+v", listed.Consumers, listed.Repairs, wantStream, wantRepairs)
		}
	})
}
