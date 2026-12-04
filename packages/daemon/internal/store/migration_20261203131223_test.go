package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// stepSuspensionVersion is the version of the migration this file tests, so the test migrates
// through everything up to it and no further, and reverses it alone.
const stepSuspensionVersion = 20261203131223

// stepSuspensionRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const stepSuspensionRelease = "the release that marks a claim's step suspension and records a delivery's agent"

// 20261203131223 writes a new key of a supervise start, releaseResume, the mark a cancelled idle
// release's resume carries (record.SuperviseRequest.ReleaseResume), a key the release before does
// not know: it decodes strictly, so a start left queued with it would fail at every attempt. The way
// back, the last paragraph of the migration's header (migrations.WayBack), takes that key off each
// queued supervise row and leaves every other key and every other row, drops the two columns and
// deletes the version row, so the start decodes as the release before decodes it.
func TestTheReleaseResumeKeyIsTakenOffByTheWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, stepSuspensionVersion)

	const start = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"task":"Continue.","releaseResume":true}`
	const notice = `{"kind":"task-stopped","role":"implementer","releaseResume":true}`
	var startID, noticeID int64
	for _, row := range []struct {
		kind, payload string
		id            *int64
	}{{"supervise", start, &startID}, {"notice", notice, &noticeID}} {
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, now(), '', '') returning id`, row.kind, row.payload).Scan(row.id); err != nil {
			t.Fatalf("queue the %s row: %v", row.kind, err)
		}
	}

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, stepSuspensionVersion, stepSuspensionRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}

	var payload []byte
	if err := store.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, startID).Scan(&payload); err != nil {
		t.Fatalf("read the start after the way back: %v", err)
	}
	var before, after map[string]any
	if err := json.Unmarshal([]byte(start), &before); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(payload, &after); err != nil {
		t.Fatal(err)
	}
	delete(before, "releaseResume")
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("the start after the way back = %v, want %v: releaseResume taken off and every other key kept", after, before)
	}
	decoded, err := record.DecodeOutboxPayload(record.OutboxRow{ID: startID, Kind: record.OutboxKind("supervise"), Payload: payload})
	if err != nil {
		t.Fatalf("decode the start after the way back as the release before does: %v", err)
	}
	if decoded.(record.SuperviseRequest).ReleaseResume {
		t.Fatalf("the start after the way back still marks releaseResume")
	}
	if got := rowsAsText(t, store, "select (payload ? 'releaseResume')::text from outbox where id = $1", noticeID); !reflect.DeepEqual(got, []string{"true"}) {
		t.Fatalf("the notice after the way back = %v, want it as it was: the way back takes the key off supervise rows alone", got)
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, stepSuspensionVersion); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the version rows of the migration after the way back = %v, want none", got)
	}
}
