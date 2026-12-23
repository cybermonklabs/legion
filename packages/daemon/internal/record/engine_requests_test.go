package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/engineevent"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestEngineRequestKeepsOneOutboxRowAndOneAnswer(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	ctx := pg.Worker(t.Context(), pg.ClassFacts)
	now := time.Now().UTC()
	records := NewStore()
	const issue = "TEST-1"
	const id = "00000000-0000-4000-8000-000000000009"
	wire := []byte(`{"request_id":"00000000-0000-4000-8000-000000000009","run_epoch":2,"mode_epoch":3,"expected_revision":4,"authority_epoch":1,"session_attempt":"00000000-0000-4000-8000-000000000008"}`)
	request := EngineRequest{ID: id, Issue: issue, Kind: "architect_authority", RunEpoch: 2, ModeEpoch: 3, ExpectedRevision: 4, Body: wire}
	queue := func(end error) (int64, error) {
		t.Helper()
		var row int64
		err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			row, err = QueueEngineRequest(ctx, tx, records, request, now)
			if err != nil {
				return err
			}
			return end
		})
		return row, err
	}
	counts := func(want int) {
		t.Helper()
		var requests, posts int
		err := pool.QueryRow(ctx, `select (select count(*) from engine_requests where issue_key = $1),
			(select count(*) from outbox where issue = $1 and kind = 'engine_request')`, issue).Scan(&requests, &posts)
		if err != nil || requests != want || posts != want {
			t.Fatalf("requests = %d, posts = %d, error %v; want %d of each", requests, posts, err, want)
		}
	}
	rollback := errors.New("fixture aborts the caller's transaction")
	if _, err := queue(rollback); !errors.Is(err, rollback) {
		t.Fatalf("queue before rollback: %v", err)
	}
	counts(0)
	row, err := queue(nil)
	if err != nil || row <= 0 {
		t.Fatalf("queue: row %d, error %v", row, err)
	}
	if replay, err := queue(nil); err != nil || replay != row {
		t.Fatalf("queue replay: row %d, error %v; want row %d", replay, err, row)
	}
	counts(1)
	reason := "authority_stale"
	answer := engineevent.EngineHTTPAnswer{RequestID: id, RequestKind: request.Kind, Answer: "refused", Reason: &reason, CurrentRevision: 8}
	settle := func(issue string, answer engineevent.EngineHTTPAnswer, want bool) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			changed, err := SettleEngineRequest(ctx, tx, issue, answer, now)
			if err == nil && changed != want {
				t.Fatalf("settle %s on %s changed %t; want %t", answer.Answer, issue, changed, want)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	settle("TEST-2", answer, false)
	settle(issue, answer, true)
	settle(issue, engineevent.EngineHTTPAnswer{RequestID: id, RequestKind: request.Kind, Answer: "committed", CurrentRevision: 9}, false)
	got, found, err := ReadEngineRequest(ctx, pool, id)
	if err != nil || !found || got.State != "refused" || got.Answer.CurrentRevision != 8 || got.Answer.Reason == nil || *got.Answer.Reason != reason ||
		got.ModeEpoch != 3 || got.OutboxID != row || string(got.Body) != string(wire) {
		t.Fatalf("stored request = %+v, found %t, error %v", got, found, err)
	}
}
