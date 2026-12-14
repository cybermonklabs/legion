package store

import (
	"context"
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// dropHeldCatchUpsVersion is the version of the migration this file tests.
const dropHeldCatchUpsVersion = 20261214120100

// 20261214120100 deletes every catch-up an earlier release left held on its wake pacing, at
// next_at 2100-01-01, and takes the keys of the pacing's account of a catch-up's wait off every
// queued notice, which this release's notice refuses on decode. A catch-up due at a moment of its
// own and a held row of another kind stand; a notice that never carried the keys is left as it
// was. Each queued notice then decodes as this release reads it.
func TestTheHeldCatchUpsGoAndTheNoticesLoseThePacingsAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, dropHeldCatchUpsVersion-1)
	insert := func(kind, payload, nextAt string) int64 {
		t.Helper()
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, $3, '', '') returning id`, kind, payload, nextAt).Scan(&id); err != nil {
			t.Fatalf("queue %s: %v", payload, err)
		}
		return id
	}
	const catchUp = `{"kind":"catch-up","role":"architect","catch_up":{"generation":1,"launch":2,"gates":[],"issues":[]}`
	held := insert("notice", catchUp+`,"paced_at":"2100-01-01T00:00:00Z","paced_from":"2026-12-13T20:50:00Z"}`, "2100-01-01T00:00:00Z")
	letOut := insert("notice", catchUp+`,"paced_at":"2026-12-13T21:00:00Z","paced_from":"2026-12-13T20:50:00Z","paced_turns":3,`+
		`"paced_due":"2026-12-13T20:58:00Z","paced_passed_by":1,"paced_left_ahead":1,"paced_late":2000000000}`, "2026-12-13T21:00:00Z")
	plain := insert("notice", `{"kind":"phase-finished","role":"architect","phase":"testing","summary":"the tests are green"}`, "2026-12-13T21:00:00Z")
	otherHeld := insert("notice", `{"kind":"held","role":"architect","reason":"waiting"}`, "2100-01-01T00:00:00Z")

	migrateThrough(t, store, dropHeldCatchUpsVersion)
	if got := rowsAsText(t, store, `select id::text from outbox order by id`); !reflect.DeepEqual(got,
		[]string{strconv.FormatInt(letOut, 10), strconv.FormatInt(plain, 10), strconv.FormatInt(otherHeld, 10)}) {
		t.Fatalf("the rows after the migration = %v, want every row but the held catch-up %d", got, held)
	}
	for _, id := range []int64{letOut, plain} {
		var row record.OutboxRow
		if err := store.Pool().QueryRow(ctx, `select id, kind, issue, payload from outbox where id = $1`, id).
			Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("read row %d: %v", id, err)
		}
		if _, err := record.DecodeOutboxPayload(row); err != nil {
			t.Fatalf("row %d after the migration = %s, which this release refuses: %v", id, row.Payload, err)
		}
	}
	if got := rowsAsText(t, store, `select payload::text from outbox where id = $1`, plain); !reflect.DeepEqual(got,
		[]string{`{"kind": "phase-finished", "role": "architect", "phase": "testing", "summary": "the tests are green"}`}) {
		t.Fatalf("the notice that carried no account = %v, want it as it was", got)
	}
}
