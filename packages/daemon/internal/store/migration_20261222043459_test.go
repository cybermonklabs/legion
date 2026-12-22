package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// An upgraded database holds no queued row of the idle release or of its backstop, which this
// release refuses to decode (record.DecodeOutboxPayload): 20261222043457_idle_release_removed
// deletes a pod's role stop (op `release`) and takes the mark `releaseResume` off a cancelled
// release's resume, which stays as the plain start that is its claim's one wake, and
// 20261222043459_backstop_wakes_removed deletes the start a due backstop queued (wake kind
// `backstop`). Another wake's start and a phase start stay, and each decodes.
func TestTheUpgradeLeavesNoQueuedRowOfTheIdleReleaseOrItsBackstop(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, idleReleaseRemovedVersion-1)
	execAll(t, st, `insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(1, 'supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"task":"The backstop came due.","wakeKind":"backstop","wakeDetail":"the backstop of LEGION-1"}', 0, now(), ''),
		(2, 'supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"tester","generation":1,"task":"CI settled.","wakeKind":"checks","wakeDetail":"head1 passed"}', 0, now(), ''),
		(3, 'supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"phase":"implementing","task":"Continue."}', 0, now(), ''),
		(4, 'supervise', 'LEGION-1', '{"op":"release","tree":"LEGION-1","role":"implementer","generation":1}', 0, now(), ''),
		(5, 'supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"implementer","generation":1,"task":"Continue.","releaseResume":true}', 0, now(), '')`)

	migrateThrough(t, st, backstopWakesRemovedVersion)

	if got, want := rowsAsText(t, st, `select id::text from outbox order by outbox.id`), []string{"2", "3", "5"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the upgrade holds rows %q, want %q: the other wake's start, the phase start and the cancelled release's resume", got, want)
	}
	if got, want := rowsAsText(t, st, `select payload::text from outbox where id = 5`), []string{
		`{"op": "start", "role": "implementer", "task": "Continue.", "tree": "LEGION-1", "generation": 1}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the cancelled release's resume is %q, want %q: the start without its mark", got, want)
	}
	rows, err := st.Pool().Query(t.Context(), `select id, kind, issue, payload from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatal(err)
		}
		if _, err := record.DecodeOutboxPayload(row); err != nil {
			t.Errorf("row %d left by the upgrade does not decode: %v", row.ID, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}
