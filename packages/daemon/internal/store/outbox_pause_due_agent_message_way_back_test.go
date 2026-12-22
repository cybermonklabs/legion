package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The migration rebuilds outbox_pause_due under its name with agent_message in its predicate, on
// a database that 20261213032308 last gave the index. Its way back restores the predicate
// 20261213032308 wrote and deletes only its own version row, so a roll-forward runs it again.
// Neither direction changes a queued row. The upgrade and the roll forward each migrate through
// this version alone (migrateThrough), so neither counts a migration stamped above it.
func TestThePauseDueAgentMessageMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const version = 20261213051351
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	predicate := func() string {
		t.Helper()
		var p string
		var valid bool
		if err := st.Pool().QueryRow(ctx, `select pg_get_expr(i.indpred, i.indrelid), i.indisvalid
			from pg_index i join pg_class c on c.oid = i.indexrelid where c.relname = 'outbox_pause_due'`).Scan(&p, &valid); err != nil {
			t.Fatal(err)
		}
		if !valid {
			t.Fatal("outbox_pause_due is not valid")
		}
		return p
	}
	versions := func() string {
		return strings.Join(rowsAsText(t, st, `select version::text from schema_version
			where version in (20261212064021, $1) order by version`, version), ",")
	}
	rows := func() string {
		return strings.Join(rowsAsText(t, st, `select row_to_json(o)::text from (select id, kind, issue, payload,
			attempts, next_at, last_error from outbox order by id) o`), "\n")
	}
	before := predicate()
	if strings.Contains(before, "agent_message") {
		t.Fatalf("the predicate before the migration already holds agent_message: %s", before)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('notice', 'LEGION-1', '{"keep":true}', 2, now(), 'retry'),
		('agent_message', 'LEGION-2', '{"role":"implementer"}', 0, now(), '')`); err != nil {
		t.Fatal(err)
	}
	queued := rows()
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations; want this one", applied)
	}
	after := predicate()
	if !strings.Contains(after, "'agent_message'::text") || strings.Replace(after, "'agent_message'::text, ", "", 1) != before {
		t.Fatalf("the predicate after the migration = %s; want %s with agent_message added", after, before)
	}
	if got := versions(); got != "20261212064021,20261213051351" {
		t.Fatalf("versions after the upgrade = %s", got)
	}
	if got := rows(); got != queued {
		t.Fatalf("the upgrade changed queued rows:\n%s\nwant\n%s", got, queued)
	}
	block := wayBackOf(t, version, "the pause-due agent_message migration")
	for run := 1; run <= 2; run++ {
		if _, err := st.Pool().Exec(ctx, block, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("way back run %d: %v", run, err)
		}
		if got := predicate(); got != before {
			t.Fatalf("the predicate after way back run %d = %s, want %s", run, got, before)
		}
		if got := versions(); got != "20261212064021" {
			t.Fatalf("versions after way back run %d = %s", run, got)
		}
		if got := rows(); got != queued {
			t.Fatalf("way back run %d changed queued rows", run)
		}
	}
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the roll-forward applied %d migrations; want this one again", applied)
	}
	if got := predicate(); got != after {
		t.Fatalf("the predicate after the roll-forward = %s, want %s", got, after)
	}
}
