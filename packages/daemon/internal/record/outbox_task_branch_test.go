package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// An ancestry read preserves the task, attempt, and run entry it serves; a taskless read is refused.
func TestATaskAttestationReadNamesItsRun(t *testing.T) {
	now := time.Date(2026, 11, 17, 20, 0, 0, 0, time.UTC)
	read := TaskAttestationRead{Generation: 2, Task: "b", Attempt: 3, AttestationPosition: 4, AttestationEntry: 5}
	row, err := NewOutboxRow("LEGION-208", read, now)
	must(t, err)
	payload, err := DecodeOutboxPayload(row)
	must(t, err)
	if payload != read {
		t.Fatalf("decoded %#v, want %#v", payload, read)
	}
	if _, err := NewOutboxRow("LEGION-208", TaskAttestationRead{Generation: 2}, now); err == nil {
		t.Fatal("an ancestry read that names no task was queued, want it refused")
	}
}

// A running ancestry read holds starts for its issue in the lifecycle lane. A read waiting to
// retry holds no starts, and a start of another issue waits for none of this one's reads.
func TestAStartWaitsForAnAncestryReadOnlyWhileItRuns(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC().Truncate(time.Microsecond)
	enqueue := func(tx pgx.Tx, issue string, payload OutboxPayload) {
		t.Helper()
		row, err := NewOutboxRow(issue, payload, now)
		must(t, err)
		must(t, records.Enqueue(ctx, tx, row))
	}
	start := func(issue string) SuperviseRequest {
		return SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1}
	}
	inTx(t, st, func(tx pgx.Tx) {
		enqueue(tx, "LEGION-208", TaskAttestationRead{Generation: 1, Task: "b"})
		enqueue(tx, "LEGION-208", start("LEGION-208"))
		enqueue(tx, "LEGION-209", start("LEGION-209"))
	})
	var read OutboxRow
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "", nil, now.Add(time.Hour))
		must(t, err)
		if keys, want := outboxKeys(due), []string{"task_attestation_read:LEGION-208", "supervise:LEGION-208:start", "supervise:LEGION-209:start"}; !reflect.DeepEqual(keys, want) {
			t.Fatalf("due rows = %v, want %v: a queued read holds no start", keys, want)
		}
		leased, ok, err := records.ClaimRow(ctx, tx, due[0].ID, now, time.Minute)
		must(t, err)
		if !ok {
			t.Fatal("the ancestry read was not claimed")
		}
		read = leased
	})
	inTx(t, st, func(tx pgx.Tx) {
		held, err := records.HeldRows(ctx, tx, "LEGION", "LEGION-208", now)
		must(t, err)
		if len(held) != 1 || held[0].Kind != OutboxKindSupervise || held[0].WaitsOn != read.ID {
			t.Fatalf("held rows of LEGION-208 = %#v, want its start, waiting on the running ancestry read %d", held, read.ID)
		}
		must(t, records.RetryOutbox(ctx, tx, read.ID, read.LeaseToken, now.Add(time.Minute), "GitHub answered 500", nil))
	})
	inTx(t, st, func(tx pgx.Tx) {
		due, err := records.DueRows(ctx, tx, "LEGION", "LEGION-208", nil, now)
		must(t, err)
		if keys, want := outboxKeys(due), []string{"supervise:LEGION-208:start"}; !reflect.DeepEqual(keys, want) {
			t.Fatalf("due rows of LEGION-208 while its ancestry read waits to retry = %v, want %v", keys, want)
		}
	})
}
