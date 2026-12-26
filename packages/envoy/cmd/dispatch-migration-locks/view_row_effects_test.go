package main

import (
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestViewRowEffectsUsePhysicalRowsAndKeepRelationLocks(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, testdb.DatabaseOn(t, serverURL(t), "", "view_row_effects"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(ctx) })
	if _, err := conn.Exec(ctx, `
		create table source(id int primary key, note text);
		insert into source values(1,'original');
		create view source_view as select id,note from source;
		create view nested_view as select id,note from source_view;
		create table first_sink(id int);
		create table second_sink(id int);
		create function write_sinks() returns trigger language plpgsql as $$
			begin
				insert into first_sink values(new.id);
				insert into second_sink values(new.id);
				return new;
			end $$;
		create view triggered_view as select id,note from source;
		create trigger write_sinks instead of update on triggered_view for each row execute function write_sinks();
		create view ruled_view as select id,note from source;
		create rule write_sinks as on update to ruled_view do instead (
			insert into first_sink values(new.id);
			insert into second_sink values(new.id)
		);
		create table empty_source(id int primary key, note text);
		create trigger write_sinks after update on empty_source for each row execute function write_sinks();
		create view empty_view as select id,note from empty_source;
		create rule soft_delete as on delete to empty_view do instead update empty_source set note='deleted' where id=old.id;
		create materialized view stored_view as select id,note from source;
		create unique index stored_view_id on stored_view(id);
	`); err != nil {
		t.Fatal(err)
	}
	cat, err := readCatalog(ctx, conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, sql, relation, mode string
		kept, rows, refused       []string
	}{
		{"update", `update source_view set note='filled'`, "source_view", "RowExclusiveLock",
			[]string{"source", "source_view"}, []string{"source"}, nil},
		{"row_lock", `select * from source_view for update`, "source_view", "RowShareLock",
			[]string{"source", "source_view"}, []string{"source"}, nil},
		{"nested_update", `update nested_view set note='filled'`, "nested_view", "RowExclusiveLock",
			[]string{"nested_view", "source", "source_view"}, []string{"source"}, nil},
		{"view_beside_another_table", `update source_view set note='filled'; insert into first_sink values(1)`, "source_view", "RowExclusiveLock",
			[]string{"first_sink", "source", "source_view"}, []string{"first_sink", "source"},
			[]string{"first_sink, source", "first_sink, source"}},
		{"instead_of_trigger", `update triggered_view set note='filled'`, "triggered_view", "RowExclusiveLock",
			[]string{"first_sink", "second_sink", "source", "triggered_view"}, []string{"first_sink", "second_sink"},
			[]string{"first_sink, second_sink", "first_sink, second_sink"}},
		{"instead_of_rule", `update ruled_view set note='filled'`, "ruled_view", "RowExclusiveLock",
			[]string{"first_sink", "ruled_view", "second_sink", "source"}, []string{"first_sink", "second_sink"},
			[]string{"first_sink, second_sink", "first_sink, second_sink"}},
		{"rule_whose_trigger_finds_no_row", `delete from empty_view`, "empty_view", "RowExclusiveLock",
			[]string{"empty_source", "empty_view", "first_sink", "second_sink"}, []string{"empty_source", "first_sink", "second_sink"},
			[]string{"empty_source, first_sink, second_sink", "empty_source, first_sink, second_sink"}},
		{"strong_view_and_base_locks", `lock table source_view in share mode`, "source_view", "ShareLock",
			[]string{"source", "source_view"}, nil, []string{"source, source_view"}},
		{"materialized_rows", `update source set note='filled'; refresh materialized view concurrently stored_view`, "stored_view", "RowExclusiveLock",
			[]string{"source", "stored_view"}, []string{"source", "stored_view"}, []string{"source, stored_view", "source, stored_view"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			statements, err := pgmigrate.StatementLocks(ctx, tx, tc.sql, pgmigrate.LockTimeout)
			if err != nil {
				t.Fatal(err)
			}
			for _, statement := range statements {
				if len(statement.Reasons) != 0 {
					t.Fatalf("resolved SQL selected a fallback: %v", statement.Reasons)
				}
			}
			if _, err := tx.Exec(ctx, tc.sql); err != nil {
				t.Fatal(err)
			}
			locks, err := tx.Query(ctx, `select l.relation, l.mode, l.granted from pg_locks l
				join pg_class c on c.oid=l.relation
				where l.pid=pg_backend_pid() and l.locktype='relation' and c.relnamespace='public'::regnamespace`)
			if err != nil {
				t.Fatal(err)
			}
			physical, err := pgx.CollectRows(locks, func(row pgx.CollectableRow) (reducedLock, error) {
				lock := reducedLock{LockType: "relation"}
				err := row.Scan(&lock.Relation, &lock.Mode, &lock.Granted)
				return lock, err
			})
			if err != nil {
				t.Fatal(err)
			}
			transactions := nameTransactions(tc.name, []reducedTransaction{{Locks: physical}}, cat, nil, nil, 0)
			if !slices.ContainsFunc(transactions[0].Locks, func(lock observedLock) bool {
				return lock.Relation == tc.relation && lock.Mode == tc.mode && lock.Granted
			}) {
				t.Fatalf("observed locks = %+v; want %s on %s among them", transactions[0].Locks, tc.mode, tc.relation)
			}
			kept := selectRelations(statements, observedRelations(runResult{Transactions: transactions}, cat), cat).names()
			if got := slices.Sorted(maps.Keys(kept)); !slices.Equal(got, tc.kept) {
				t.Errorf("selected relations = %v, want %v", got, tc.kept)
			}
			j := judgement{Statements: statements, Catalog: cat, Kept: kept, Transactions: transactions}
			if got := j.staticRowTables(); !slices.Equal(got, tc.rows) {
				t.Errorf("static row tables = %v, want %v", got, tc.rows)
			}
			var refused []string
			for _, d := range j.oneTable().Failures {
				refused = append(refused, d.Relation)
			}
			if !slices.Equal(refused, tc.refused) {
				t.Errorf("the one-table rule refused %q, want %q", refused, tc.refused)
			}
			if tc.name == "update" || tc.name == "row_lock" {
				j.Catalog = catalog{}
				if v := j.oneTable(); v.passed() {
					t.Errorf("unknown relation kinds lost conservative row-lock evidence: %+v", v)
				}
			}
		})
	}
}

func TestAFillThroughAViewPassesUnderHoldersOnTheViewAndItsTable(t *testing.T) {
	judging := startAdded(t, "20261207235900_view_rows.up.sql", `set local lock_timeout = '500ms';
update view_rows set note = 'filled';
select * from view_rows for update;
`, `create table view_base (id int primary key, note text);
insert into view_base values (1, 'original');
create view view_rows as select id, note from view_base;
`)
	t.Parallel()
	result, _, _, _ := judging.finish(t)
	if !result.Report.passed() {
		t.Errorf("the fill through a view of one table failed: %+v", result.Report)
	}
	if got, want := slices.Sorted(maps.Keys(result.Selection.names())), []string{"view_base", "view_rows"}; !slices.Equal(got, want) {
		t.Errorf("sessions are on %v, want %v", got, want)
	}
	var runs []string
	for _, run := range result.Runs {
		runs = append(runs, run.Options.label())
		if run.Options.Kind == "holder" && !slices.Equal(run.Options.Holders, []string{holdRead, holdWrite}) {
			t.Errorf("the run %s had holders %v, want a reader and a writer", run.Options.label(), run.Options.Holders)
		}
	}
	slices.Sort(runs)
	if want := []string{"discovery", "holder view_base", "holder view_rows", "retry proof view_rows", "unheld view_base", "unheld view_rows"}; !slices.Equal(runs, want) {
		t.Errorf("the runs are %v, want %v", runs, want)
	}
}
