package daemon

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	outboxkit "github.com/sjawhar/legion/daemon/internal/outbox"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// descriptorClaim forces a row across the claim boundary so the test can exercise the
// descriptor's own unreadable check. Production's claim would refuse the stored row.
type descriptorClaim struct {
	record.Store
	row     record.OutboxRow
	retries int
}

func (s *descriptorClaim) ClaimRow(context.Context, pgx.Tx, int64, time.Time, time.Duration) (record.OutboxRow, bool, error) {
	return s.row, true, nil
}

func (s *descriptorClaim) RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, lease string, at time.Time, why string, awaitsPodAt *time.Time) error {
	s.retries++
	return s.Store.RetryOutbox(ctx, tx, id, lease, at, why, awaitsPodAt)
}

func TestADescriptorLeavesAnUnreadableRowInPlace(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	now := time.Now().UTC()
	payload := record.MessagePost{Body: "the validator would drop this if it were readable"}
	row := mustOutboxRow(t, "LEGION-208", payload, now)
	readable := row
	row.Payload = json.RawMessage(critPayload(t, payload))
	row.ID = plantOutboxRow(t, pool, row.Issue, row.Kind, record.LaneBoard, string(row.Payload), now)
	row.LeaseToken = "test-lease"
	leaseUntil := now.Add(outboxLease)
	row.LeaseUntil = &leaseUntil
	if _, err := pool.Exec(ctx, `update outbox set lease_token = $2, lease_until = $3 where id = $1`, row.ID, row.LeaseToken, leaseUntil); err != nil {
		t.Fatal(err)
	}
	before, found := keptColumnsOf(t, pool, row.ID)
	if !found {
		t.Fatal("did not plant the descriptor's row")
	}

	var validations, executions, finishes int
	entry := outboxkit.Describe(outboxkit.Descriptor[record.MessagePost, struct{}]{
		Validate: func(context.Context, record.OutboxRow, record.MessagePost) (struct{}, outboxkit.Verdict, error) {
			validations++
			return struct{}{}, outboxkit.Verdict{Drop: "the readable control is stale"}, nil
		},
		Execute: func(context.Context, record.OutboxRow, record.MessagePost, struct{}) error {
			executions++
			return nil
		},
	})
	registry, err := outboxkit.NewRegistry([]record.OutboxKind{row.Kind}, entry)
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	records := &descriptorClaim{Store: record.NewStore(), row: row}
	runner := &outbox{pool: pool, records: records, now: func() time.Time { return now }, log: jsonLogger(logs),
		failFinish: func(record.OutboxRow) error { finishes++; return nil }}
	runner.effectsOnce.Do(func() { runner.registry = registry })
	if err := runner.execute(ctx, readable); err != nil || validations != 1 || executions != 0 {
		t.Fatalf("readable control: error=%v, validations=%d, executions=%d; want one stale validation", err, validations, executions)
	}
	if err := runner.execute(ctx, row); err == nil {
		t.Error("unreadable row returned success instead of an unreadable verdict")
	}
	if err := runner.runRow(ctx, row); err != errOutboxClaimedUnreadable {
		t.Errorf("run row returned %v, want an unreadable claimed row", err)
	}
	if validations != 1 {
		t.Errorf("stale validator received an unreadable row: validations=%d, want only the readable control", validations)
	}
	if executions != 0 || finishes != 0 || records.retries != 0 {
		t.Errorf("unreadable row reached execution or settlement: executions=%d, finishes=%d, retries=%d (want 0)",
			executions, finishes, records.retries)
	}
	if drops := loggedLines(t, logs.String(), "outbox row dropped by its validator"); len(drops) != 1 {
		t.Errorf("stale-drop logs = %d, want only the readable control", len(drops))
	}
	if got, found := keptColumnsOf(t, pool, row.ID); !found || !reflect.DeepEqual(got, before) {
		t.Errorf("stored row changed: found=%t, got %+v, want %+v", found, got, before)
	}
}
