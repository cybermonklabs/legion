package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// slotBindingVersion is the version of the migration this file tests.
const slotBindingVersion = 20261201135504

// TestTheSlotBindingMigrationAndItsWayBack checks that upgrading confers no approval on old
// work, that a binding must be complete, and that a rollback lets one project's queued starts
// run without altering another project's starts or approvals.
func TestTheSlotBindingMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, slotBindingVersion-1)
	exec := func(sql string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	read := func(query string) bool {
		t.Helper()
		var got bool
		if err := st.Pool().QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	const empty = `num_nonnulls(slot_binding_tree, slot_binding_generation, slot_binding_task, slot_binding_pr,
		slot_binding_entry, slot_binding_head, slot_binding_at, slot_binding_owed) = 0`
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'merging', 1, 'in_progress', 'A', 1),
		('OTHER-208', 'OTHER-208', 'OTHER', 'root', 'merging', 1, 'in_progress', 'A', 1)`)
	migrateThrough(t, st, slotBindingVersion)
	if !read(`select ` + empty + ` from issues where key = 'LEGION-208'`) {
		t.Fatal("the migration gave the existing issue a binding")
	}
	_, err := st.Pool().Exec(ctx, `update issues set slot_binding_tree = tree where key = 'LEGION-208'`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.ConstraintName != "issues_slot_binding_shape" {
		t.Fatalf("set only the binding's tree: %v, want the shape check to refuse it", err)
	}
	exec(`update issues set slot_binding_tree = tree, slot_binding_generation = generation, slot_binding_task = 'default',
		slot_binding_pr = 42, slot_binding_entry = 3, slot_binding_head = 'c0de', slot_binding_at = now(), slot_binding_owed = false`)
	exec(`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error, lease_until)
		select id, 'supervise', issue, jsonb_build_object('op', op, 'phase', phase, 'task', 'do the work', 'needsSlot', true),
			id - 10, '2026-12-02 12:00:00+00', 'retry', lease_until
		from (values (11, 'LEGION-208', 'accepting', 'start', null::timestamptz),
			(12, 'LEGION-208', 'retro', 'start', null), (13, 'LEGION-208', 'merging', 'start', null),
			(14, 'LEGION-208', 'testing', 'start', null), (15, 'OTHER-208', 'merging', 'start', null),
			(16, 'LEGION-208', 'merging', 'start', now() + interval '1 hour'),
			(17, 'LEGION-208', 'merging', 'stop', null)) as starts(id, issue, phase, op, lease_until)`)
	wayBack, err := migrations.WayBack(slotBindingVersion)
	if err != nil {
		t.Fatal(err)
	}
	exec(strings.ReplaceAll(wayBack, "<PROJECT>", "LEGION"))
	if !read(`select ` + empty + ` from issues where key = 'LEGION-208'`) {
		t.Fatal("the way back left part of the project's binding")
	}
	if !read(`select slot_binding_tree = tree and slot_binding_generation = generation and slot_binding_task = 'default'
		and slot_binding_pr = 42 and slot_binding_entry = 3 and slot_binding_head = 'c0de'
		and slot_binding_at is not null and not slot_binding_owed from issues where key = 'OTHER-208'`) {
		t.Fatal("the way back changed the other project's binding")
	}
	// Row 16 is leased by the stopped daemon: the way back unmarks it too, since that daemon finishes
	// no lease and a marked start would never run under the earlier release. The lease itself stays.
	if !read(`select array_agg(id order by id) = array[11,12,13,14,15,16,17]::bigint[] and bool_and(
		attempts = id - 10 and next_at = '2026-12-02 12:00:00+00' and last_error = 'retry'
		and payload->>'task' = 'do the work' and (payload ? 'needsSlot') = (id in (14, 15, 17))
		and (lease_until is not null) = (id = 16)) from outbox`) {
		t.Fatal("the way back changed the wrong outbox rows or did not preserve their ids, leases and retry state")
	}
}
