package store

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A rollback to a strict reader still needs the migration to strip quiesce. The test exercises
// that prior reader before and after the migration as well as today's outbox decoder.
func TestTheSuperviseMigrationStripsTheQuiesceKeyFromQueuedRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, 64)
	insert := `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('supervise', $1, $2, 0, now(), '') returning id`
	var takingOver, plain int64
	if err := store.pool.QueryRow(ctx, insert, "LEGION-208",
		`{"op":"start","tree":"LEGION-208","role":"implementer","task":"fix the red","generation":3,"phase":"implementing","quiesce":"tester"}`).Scan(&takingOver); err != nil {
		t.Fatalf("queue the taking-over start the previous release wrote: %v", err)
	}
	if err := store.pool.QueryRow(ctx, insert, "LEGION-209",
		`{"op":"start","tree":"LEGION-208","role":"tester","task":"test it","generation":4,"phase":"testing"}`).Scan(&plain); err != nil {
		t.Fatalf("queue the start written without the field: %v", err)
	}
	err := strictDecodeRow(t, store, takingOver)
	if err == nil || !strings.Contains(err.Error(), `unknown field "quiesce"`) {
		t.Fatalf("strict reader before migration: %v; want refusal naming quiesce", err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the quiesce-key strip: %v", err)
	}
	for _, want := range []struct {
		id      int64
		payload record.SuperviseRequest
	}{
		{takingOver, record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: "implementer", Task: "fix the red", Generation: 3, Phase: "implementing"}},
		{plain, record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: "tester", Task: "test it", Generation: 4, Phase: "testing"}},
	} {
		if err := strictDecodeRow(t, store, want.id); err != nil {
			t.Fatalf("strict reader after migration: %v", err)
		}
		got, err := decodeRow(t, store, want.id)
		if err != nil {
			t.Fatalf("decode row %d after the migration: %v", want.id, err)
		}
		if got != want.payload {
			t.Fatalf("row %d decodes as %#v, want %#v", want.id, got, want.payload)
		}
		t.Logf("after the migration row %d runs as %#v", want.id, got)
	}
}

func strictDecodeRow(t *testing.T, store *Store, id int64) error {
	t.Helper()
	var payload []byte
	if err := store.pool.QueryRow(context.Background(), "select payload from outbox where id = $1", id).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	var request record.SuperviseRequest
	return decoder.Decode(&request)
}

// decodeRow decodes the supervise row id holds, as the outbox runner does.
func decodeRow(t *testing.T, store *Store, id int64) (any, error) {
	t.Helper()
	var payload []byte
	if err := store.pool.QueryRow(context.Background(), "select payload from outbox where id = $1", id).Scan(&payload); err != nil {
		t.Fatalf("read row %d: %v", id, err)
	}
	decoded, unreadable := record.DecodeOutboxPayload(record.OutboxRow{ID: id, Kind: record.OutboxKindSupervise, Payload: payload})
	if unreadable != nil {
		return decoded, unreadable
	}
	return decoded, nil
}
