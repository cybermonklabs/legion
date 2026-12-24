package store

import (
	"slices"
	"testing"
)

func TestTheMessagePostMigrationDoesNotRestartAKeyClock(t *testing.T) {
	t.Parallel()
	const version = 20261223211939
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)
		select kind, issue, payload::jsonb, attempts, '2026-12-22T09:00:00Z', '', '2026-12-21T08:00:00Z', lease,
			case when lease <> '' then '2026-12-21T08:01:00Z'::timestamptz end
		from (values
			('dispatch_message', 'LEGION-1', '{"body":"lost reply"}', 1, ''),
			('dispatch_message', 'LEGION-2', '{"body":"interrupted while leased"}', 0, 'old-lease'),
			('dispatch_message', 'LEGION-3', '{"body":"not tried"}', 0, ''),
			('dispatch_status', 'LEGION-4', '{"kind":"ordinary","reason":"post with the status"}', 1, ''),
			('dispatch_status', 'LEGION-5', '{"kind":"reassert"}', 0, 'old-lease'),
			('dispatch_status', 'LEGION-6', '{"kind":"ordinary"}', 1, ''),
			('role_message', 'LEGION-7', '{"body":"not a Dispatch post"}', 1, '')
		) as seeded(kind, issue, payload, attempts, lease)`)
	const queued = `select row(id, kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until)::text from outbox order by id`
	before := rowsAsText(t, st, queued)
	check := func() {
		t.Helper()
		if applied := migrateThrough(t, st, version); applied != 1 {
			t.Fatalf("apply the message post migration: applied %d migrations, want one", applied)
		}
		got := rowsAsText(t, st, `select issue || ' ' || coalesce((first_message_post_at = created_at)::text, 'unset')
			from outbox order by issue`)
		want := []string{"LEGION-1 true", "LEGION-2 true", "LEGION-3 unset", "LEGION-4 true", "LEGION-5 true", "LEGION-6 unset", "LEGION-7 unset"}
		if !slices.Equal(got, want) {
			t.Fatalf("message key clocks after the migration = %q, want %q: only a row that may have posted keeps its earliest possible post time", got, want)
		}
	}
	check()

	wayBack := wayBackOf(t, version, "the release that records the first Dispatch message post")
	execAll(t, st, wayBack, wayBack)
	if got := columnShape(t, st, "outbox", "first_message_post_at"); got != "" {
		t.Fatalf("the way back left outbox.first_message_post_at: %q", got)
	}
	if got := rowsAsText(t, st, queued); !slices.Equal(got, before) {
		t.Fatalf("the way back changed the queued rows:\nbefore %q\nafter %q", before, got)
	}
	check()
}
