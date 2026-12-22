package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// plantMergeRead stores payload as a merge_read row of issue, as a newer build may have written it,
// and answers its id.
func plantMergeRead(t *testing.T, tx pgx.Tx, issue, payload string) int64 {
	t.Helper()
	var id int64
	if err := tx.QueryRow(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, $2, $3::jsonb, 0, now(), '') returning id`, string(OutboxKindMergeRead), issue, payload).Scan(&id); err != nil {
		t.Fatalf("plant the merge read of %s: %v", issue, err)
	}
	return id
}

// mergeReadPayloads is each merge_read row of issue, by id.
func mergeReadPayloads(t *testing.T, tx pgx.Tx, issue string) map[int64]string {
	t.Helper()
	rows, err := tx.Query(context.Background(), `select id, payload::text from outbox where kind = $1 and issue = $2`, string(OutboxKindMergeRead), issue)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	byID := map[int64]string{}
	for rows.Next() {
		var id int64
		var payload string
		if err := rows.Scan(&id, &payload); err != nil {
			t.Fatal(err)
		}
		byID[id] = payload
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return byID
}

func TestUnreadMergeReadsAnswersTheRowsThisBuildReadsAndSkipsTheOthers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		queued, err := records.QueueMergeRead(ctx, tx, MergeRead{Issue: "LEGION-301", Generation: 3, Requester: RequesterPerson, Request: "new work",
			Progress: MergeReadProgress{State: MergeReadStateUnread}}, time.Now())
		if err != nil || !queued {
			t.Fatalf("queue the readable merge read = %t, %v, want queued", queued, err)
		}
		unknownValue := plantMergeRead(t, tx, "LEGION-302",
			`{"issue":"LEGION-302","generation":3,"requester":"probe-unknown-word","request":"new work","progress":{"state":"unread"}}`)
		unknownCrit := plantMergeRead(t, tx, "LEGION-303",
			`{"issue":"LEGION-303","generation":3,"requester":"person","request":"new work","progress":{"state":"unread"},"probeKey":1,"crit":["probeKey"]}`)
		wrongType := plantMergeRead(t, tx, "LEGION-304",
			`{"issue":"LEGION-304","generation":"three","requester":"person","request":"new work","progress":{"state":"unread"}}`)
		reads, err := records.UnreadMergeReads(ctx, tx, "LEGION")
		if err != nil {
			t.Fatalf("read the unread merge reads beside rows %d, %d and %d this build cannot read: %v", unknownValue, unknownCrit, wrongType, err)
		}
		if len(reads) != 1 || reads[0].Read.Issue != "LEGION-301" || reads[0].Unreadable != nil {
			t.Fatalf("unread merge reads = %+v, want the one readable row of LEGION-301", reads)
		}
	})
}

func TestPendingMergeReadAnswersARowThisBuildCannotReadAsStanding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-302"
	const payload = `{"issue":"LEGION-302","generation":3,"requester":"probe-unknown-word","request":"new work"}`
	inTx(t, st, func(tx pgx.Tx) {
		id := plantMergeRead(t, tx, issue, payload)
		before := mergeReadPayloads(t, tx, issue)
		pending, err := records.PendingMergeRead(ctx, tx, issue)
		if err != nil {
			t.Fatalf("read the merge read of %s: %v, want it answered as standing", issue, err)
		}
		if pending == nil || pending.ID != id || pending.Unreadable == nil || pending.Unreadable.Why != UnreadableValue || !reflect.DeepEqual(pending.Read, MergeRead{}) {
			t.Fatalf("pending merge read = %+v, want row %d standing with no read and the verdict value", pending, id)
		}
		queued, err := records.QueueMergeRead(ctx, tx, MergeRead{Issue: issue, Generation: 4, Requester: RequesterPerson, Request: "later work"}, time.Now())
		if err != nil || queued {
			t.Fatalf("queue a second merge read beside row %d = %t, %v, want none queued", id, queued, err)
		}
		after := mergeReadPayloads(t, tx, issue)
		if len(after) != 1 || after[id] != before[id] {
			t.Fatalf("merge_read rows of %s = %v, want row %d alone and unchanged, %v", issue, after, id, before)
		}
	})
}

func TestMergeReadsReturnsHistoryErrorBesideUnreadablePendingRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	const issue = "LEGION-302"
	const payload = `{"issue":"LEGION-302","generation":3,"requester":"probe-unknown-word","request":"new work"}`
	inTx(t, st, func(tx pgx.Tx) {
		// An outbox row can exist without a corresponding issue record.
		id := plantMergeRead(t, tx, issue, payload)
		pending, _, err := MergeReadsOf(ctx, records, tx, issue)
		if pending == nil || pending.ID != id || pending.Unreadable == nil || pending.Unreadable.Why != UnreadableValue {
			t.Fatalf("pending merge read = %+v, want unreadable row %d", pending, id)
		}
		const want = "read the merge history of " + issue + ": the issue has no record"
		if err == nil || err.Error() != want {
			t.Fatalf("merge history error = %v, want %q", err, want)
		}
	})
}
