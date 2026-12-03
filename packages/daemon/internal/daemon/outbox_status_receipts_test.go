package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// TestAStatusCallReadingIsOvertakenByAnotherCallButNotADroppedCall fences a
// later caller only when the preceding write still held its lease at the reply.
func TestAStatusCallReadingIsOvertakenByAnotherCallButNotADroppedCall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		drop bool
	}{{"the row still held its lease when Dispatch answered", false}, {"the row was dropped before Dispatch answered", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-844"
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			write := record.OrdinaryStatusWrite("backlog", "in_progress", "")
			write.ObservedSeq, write.Call, write.Generation, write.Entry = 5, "set_status", 1, 1
			queued, err := record.NewOutboxRow(key, write, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			row := leasedOutboxRow(t, pool, records, queued)
			if tc.drop {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := records.DropStatusWrites(ctx, tx, key)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			shown := dispatch.Issue{Key: key, LastSeq: 6, Status: "backlog"}
			client := &fencedDispatch{events: []json.RawMessage{issueEvent(key, 6, "issue.updated",
				dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)}, map[string]any{"changed": []string{"status"}})}}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger()}
			if err := runner.rememberCallWrites(ctx, row, write, []dispatch.StatusChangeEntry{{Key: key, Issue: &shown}}); err != nil {
				t.Fatal(err)
			}
			later := record.OutboxRow{ID: row.ID + 1, Issue: key}
			got, err := runner.readingOvertaken(ctx, later, write, shown)
			if err != nil || got == tc.drop {
				t.Fatalf("reading overtaken = %t, %v; want %t", got, err, !tc.drop)
			}
		})
	}
}
