package store

import (
	"context"
	"testing"
)

func TestEveryQueuedStatusRowCarriesItsKindAfter20261102003600(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, store, 20261029121200)
	rows := []struct {
		name, issue, payload string
		want                 string
	}{
		{name: "a person's handover", issue: "LEGION-208", want: "person-handover",
			payload: `{"status":"todo","observedStatus":"triage","personHandover":true}`},
		{name: "a re-assert", issue: "LEGION-209", want: "reassert",
			payload: `{"status":"in_progress","observedStatus":"done","reassert":true}`},
		{name: "a hand-over", issue: "LEGION-210", want: "hand-over",
			payload: `{"status":"todo","observedStatus":"in_progress","handOver":true,"handOverTree":"LEGION-200","handOverLinger":3}`},
		{name: "an unmarked write", issue: "LEGION-211", want: "ordinary",
			payload: `{"status":"testing","observedStatus":"in_progress"}`},
		{name: "an unmarked re-assert, as the release before this one queued one", issue: "LEGION-212", want: "reassert",
			payload: `{"status":"retro","observedStatus":"done"}`},
		{name: "an unmarked park a session wrote over, observed at backlog", issue: "LEGION-213", want: "reassert",
			payload: `{"status":"in_progress","observedStatus":"backlog"}`},
		{name: "a person's handover of a parked root, which the re-assert arm would also match", issue: "LEGION-215",
			want:    "person-handover",
			payload: `{"status":"todo","observedStatus":"backlog","personHandover":true}`},
		{name: "an unmarked close, as a merge queued one", issue: "LEGION-214", want: "close",
			payload: `{"status":"done","observedStatus":"in_progress","reason":"merged"}`},
		{name: "a write that matches the re-assert arm and the close arm", issue: "LEGION-216",
			want:    "reassert",
			payload: `{"status":"done","observedStatus":"done"}`},
	}
	for _, row := range rows {
		if _, err := store.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('dispatch_status', $1, $2, 0, now(), '')`, row.issue, row.payload); err != nil {
			t.Fatalf("queue %s: %v", row.name, err)
		}
	}

	migrateThrough(t, store, 20261102003600)

	for _, row := range rows {
		var kind string
		if err := store.Pool().QueryRow(ctx, "select coalesce(payload->>'kind', '') from outbox where issue = $1", row.issue).Scan(&kind); err != nil {
			t.Fatalf("read %s after the migration: %v", row.name, err)
		}
		if kind != row.want {
			t.Fatalf("%s carries kind %q after the migration, want %q", row.name, kind, row.want)
		}
	}
	var tree string
	var linger int64
	if err := store.Pool().QueryRow(ctx,
		"select payload->>'handOverTree', (payload->>'handOverLinger')::bigint from outbox where issue = 'LEGION-210'").Scan(&tree, &linger); err != nil {
		t.Fatalf("read the migrated hand-over's fence: %v", err)
	}
	if tree != "LEGION-200" || linger != 3 {
		t.Fatalf("the migrated hand-over is fenced on %s at linger %d, want LEGION-200 at 3", tree, linger)
	}
	var old int
	if err := store.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'dispatch_status'
		and (payload->>'personHandover' is not null or payload->>'reassert' is not null or payload->>'handOver' is not null)`).Scan(&old); err != nil {
		t.Fatal(err)
	}
	if old != 0 {
		t.Fatalf("%d status rows still carry one of the three old marks, want none: a payload with one fails its decode", old)
	}
}
