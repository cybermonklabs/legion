package record

import (
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestWakeDiscardLookup(t *testing.T) {
	t.Parallel()
	lookup, err := os.ReadFile("testdata/wake_discard_id.sql")
	must(t, err)
	const brokerTime = "2026-01-02T03:04:05.123456789Z"
	observed, err := time.Parse(time.RFC3339Nano, brokerTime)
	must(t, err)

	for _, tc := range []struct {
		name        string
		generations []int64
		applied     bool
		wantFirst   bool
	}{
		{"applied wake returns the truncated row, not the rounded competitor", []int64{1}, true, true},
		{"no applied wake", []int64{1}, false, false},
		{"two open give-ups for the same broker message", []int64{1, 2}, true, false},
		{"only a generation-2 give-up", []int64{2}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := migratedStore(t)
			message := failingMessage("LEGION", 83)
			message.Consumer = "legion-go-LEGION-wake-project"
			message.Subject = "notifications.legion.legion.wake"
			message.EventSource, message.EventID = "envoy", "verified-wake"
			message.WakeStreamID, message.StoredAt = "restored-stream", observed
			var first int64
			for i, generation := range tc.generations {
				message.WakeRecordGeneration = generation
				row := giveUpAt(t, st, message, observed.Add(time.Minute))
				if i == 0 {
					first = row.ID
				}
			}
			var competitor int64
			if tc.wantFirst {
				// Keep the event ID, sequence and stream the same on the rounded timestamp.
				message.StoredAt = time.Date(2026, 1, 2, 3, 4, 5, 123457000, time.UTC)
				competitor = giveUpAt(t, st, message, observed.Add(time.Minute)).ID
				message.WakeStreamID, message.StoredAt = "different-stream", observed
				giveUpAt(t, st, message, observed.Add(time.Minute))
			}
			inTx(t, st, func(tx pgx.Tx) {
				// A different applied wake must not authorize discard when this one did not apply.
				eventID := "different-wake"
				if tc.applied {
					eventID = message.EventID
				}
				_, err := NewStore().MarkProcessed(ctx, tx, "envoy", eventID)
				must(t, err)
			})

			tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
			must(t, err)
			defer tx.Rollback(ctx)
			_, err = tx.Exec(ctx, `select set_config('legion.discard_project', 'LEGION', true),
				set_config('legion.discard_stream_id', 'restored-stream', true),
				set_config('legion.discard_stream_seq', '83', true),
				set_config('legion.discard_stored_at', $1, true),
				set_config('legion.discard_applied_event_id', $2, true)`, brokerTime, message.EventID)
			must(t, err)
			rows, err := tx.Query(ctx, string(lookup))
			must(t, err)
			ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
			must(t, err)
			if tc.wantFirst {
				if slices.Equal(ids, []int64{competitor}) {
					t.Fatalf("lookup rounded the broker timestamp and selected competitor %d, want truncated row %d", competitor, first)
				}
				if !slices.Equal(ids, []int64{first}) {
					t.Fatalf("lookup at %s returned %v, want truncated row %d, not rounded competitor %d", brokerTime, ids, first, competitor)
				}
			} else if len(ids) != 0 {
				t.Fatalf("must not authorize a discard: lookup returned %v", ids)
			}
			must(t, tx.Commit(ctx))
		})
	}
}
