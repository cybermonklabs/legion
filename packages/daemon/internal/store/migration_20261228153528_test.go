package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const closeRequestRowsVersion = 20261228153528

func TestTheCloseRequestMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, closeRequestRowsVersion-1)
	if !tableExists(t, store, "status_write_ids") {
		t.Fatalf("status_write_ids is missing before migration %d, want the table that migration drops", closeRequestRowsVersion)
	}
	if _, err := store.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'admitted', 2, 'todo', 'A', 12)`); err != nil {
		t.Fatalf("seed the issue: %v", err)
	}
	queued := []struct {
		name, kind, payload string
		stays               bool
	}{
		{"a set-back", "dispatch_status", `{"kind":"reassert","status":"in_progress","observedStatus":"done","observedSeq":11}`, false},
		{"a next change's todo", "dispatch_status", `{"kind":"next-change-todo","status":"todo","observedStatus":"retro"}`, false},
		{"a set-back's notice", "notice", `{"kind":"status-reasserted","role":"architect","reason":"session s set LEGION-208 to done"}`, false},
		{"an admission write", "dispatch_status", `{"kind":"ordinary","status":"in_progress","observedStatus":"todo"}`, true},
		{"a close", "dispatch_status", `{"kind":"close","status":"done","observedStatus":"in_progress","reason":"merged","closeGeneration":2}`, true},
		{"another notice", "notice", `{"kind":"child-status","role":"architect","reason":"LEGION-209 is todo"}`, true},
	}
	ids := make([]int64, len(queued))
	for i, q := range queued {
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, now(), '', '') returning id`, q.kind, q.payload).Scan(&ids[i]); err != nil {
			t.Fatalf("queue %s: %v", q.name, err)
		}
		row := record.OutboxRow{ID: ids[i], Kind: record.OutboxKind(q.kind), Issue: "LEGION-208", Payload: []byte(q.payload)}
		if _, err := record.DecodeOutboxPayload(row); q.stays != (err == nil) {
			t.Fatalf("this release's decode of %s = %v; the control wants it to refuse exactly the rows the migration deletes", q.name, err)
		}
	}
	if _, err := store.Pool().Exec(ctx, `insert into status_write_ids (write_id, issue, outbox_row, read_seq) values
		('3d6f0b7e-2c41-4a95-b8e3-5f1a9c0d7e26', 'LEGION-208', $1, 12)`, ids[1]); err != nil {
		t.Fatalf("seed the todo's identity: %v", err)
	}

	if applied := migrateThrough(t, store, closeRequestRowsVersion); applied != 1 {
		t.Fatalf("migration %d applied %d migrations, want it alone", closeRequestRowsVersion, applied)
	}
	var kept []int64
	for i, q := range queued {
		if q.stays {
			kept = append(kept, ids[i])
		}
	}
	rows, err := store.Pool().Query(ctx, `select id from outbox order by id`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(left, kept) {
		t.Fatalf("the outbox after the migration holds rows %v, want %v: every row of this release's kinds and none of the deleted ones", left, kept)
	}
	if tableExists(t, store, "status_write_ids") {
		t.Fatalf("status_write_ids stands after migration %d, want it dropped", closeRequestRowsVersion)
	}

	var refusedNotice int64
	if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
		values ('notice', 'LEGION-208', '{"kind":"close-refused","role":"architect","reason":"Dispatch did not close LEGION-208"}', 0, now(), '', '')
		returning id`).Scan(&refusedNotice); err != nil {
		t.Fatalf("queue a close-refused notice: %v", err)
	}
	block := wayBackOf(t, closeRequestRowsVersion, "the release whose close is a request")
	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run %d of the way back the header of migration %d carries: %v", run, closeRequestRowsVersion, err)
		}
	}
	for column, want := range map[string]string{
		"write_id":    "uuid nullable=NO default=",
		"issue":       "text nullable=NO default=",
		"outbox_row":  "bigint nullable=NO default=",
		"read_seq":    "bigint nullable=NO default=",
		"matched_seq": "bigint nullable=YES default=",
		"key_round":   "integer nullable=NO default=0",
		"created_at":  "timestamp with time zone nullable=NO default=now()",
	} {
		if got := columnShape(t, store, "status_write_ids", column); got != want {
			t.Errorf("status_write_ids.%s after the way back = %q, want %q, as the release before made it", column, got, want)
		}
	}
	for _, trigger := range []string{"status_write_ids_tree_fence", "status_write_ids_truncate_fence"} {
		var fenced bool
		if err := store.Pool().QueryRow(ctx, `select exists (select 1 from pg_trigger t join pg_proc p on p.oid = t.tgfoid
			where t.tgrelid = 'status_write_ids'::regclass and t.tgname = $1 and p.proname = 'legion_tree_fence')`, trigger).Scan(&fenced); err != nil {
			t.Fatalf("read trigger %s after the way back: %v", trigger, err)
		}
		if !fenced {
			t.Errorf("status_write_ids after the way back has no %s, want the write fence the release before gave it", trigger)
		}
	}
	var refusedLeft int
	if err := store.Pool().QueryRow(ctx, `select count(*) from outbox where id = $1`, refusedNotice).Scan(&refusedLeft); err != nil {
		t.Fatal(err)
	}
	if refusedLeft != 0 {
		t.Errorf("the close-refused notice stands after the way back, want it deleted: the release before refuses that notice kind")
	}
	if got := timesRecorded(t, store, closeRequestRowsVersion); got != 0 {
		t.Errorf("the version rows of migration %d after the way back = %d, want none", closeRequestRowsVersion, got)
	}
	if applied := migrateThrough(t, store, closeRequestRowsVersion); applied != 1 {
		t.Fatalf("the roll forward after the way back applied %d migrations, want migration %d again", applied, closeRequestRowsVersion)
	}
	if tableExists(t, store, "status_write_ids") {
		t.Fatalf("status_write_ids stands after the roll forward, want it dropped again")
	}
}
