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

// TestAStatusCallReadingIsOvertakenByAnotherCallButNotADroppedCall covers the
// opposite of the old rule: an earlier call's move does not refuse the later todo.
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
			seedRecord(t, pool, record.Issue{
				Key: key, Status: "todo", DispatchStatus: "backlog",
				LastDispatchSeq: 6, SeenSeq: 6,
			})
			queue := func(status, observed string) (record.OutboxRow, record.StatusWrite) {
				t.Helper()
				write := record.OrdinaryStatusWrite(status, observed, "")
				write.ObservedSeq, write.Call = 5, "set_status"
				var queued record.OutboxRow
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					queued, err = record.NewFencedRow(ctx, tx, records, key, write, time.Now())
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return leasedOutboxRow(t, pool, records, queued), write
			}
			row, write := queue("backlog", "in_progress")
			if tc.drop {
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := records.DropStatusWrites(ctx, tx, key)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			shown := dispatch.Issue{Key: key, LastSeq: 6, Status: "backlog"}
			// Use a session actor so the recorded row, not just the daemon's actor ID,
			// identifies the earlier move.
			client := &fencedDispatch{outboxDispatch: outboxDispatch{issue: shown}, events: []json.RawMessage{issueEvent(key, 6, "issue.updated",
				dispatch.Actor{Kind: "session", ID: "earlier-call-writer"}, map[string]any{"changed": []string{"status"}})}}
			runner := &outbox{pool: pool, records: records, dispatch: client, log: quietLogger()}
			if err := runner.rememberCallWrites(ctx, row, write, []dispatch.StatusChangeEntry{{Key: key, Issue: &shown}}); err != nil {
				t.Fatal(err)
			}
			later, _ := queue("todo", "backlog")
			if err := runner.execute(ctx, later); err != nil {
				t.Fatal(err)
			}
			if client.issue.Status != "todo" || len(client.at) != 1 || client.at[0] != 6 {
				t.Fatalf("later todo left Dispatch at %s and sent at %v; want todo sent at [6]", client.issue.Status, client.at)
			}
		})
	}
}
