package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg"
)

// A row is numbered as it is logged and shows as its transaction commits, so a row can show after a
// later-numbered one. That holds too where the late transaction is the newest that runs, which a
// snapshot does not list among those in progress.
func TestARowWhoseTransactionCommitsAfterALaterRowIsStillRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		newest bool
	}{{"an older transaction's", false}, {"the newest transaction's", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, err := pgxpool.New(ctx, testpg.URL(t))
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, pool.Close)
			if _, err := pool.Exec(ctx, `create table notes (id int primary key)`); err != nil {
				t.Fatal(err)
			}
			if _, err := sidebyside.InstallChangeLog(ctx, pool); err != nil {
				t.Fatal(err)
			}
			begin := func() pgx.Tx {
				tx, err := pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
				if _, err := tx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
					t.Fatal(err)
				}
				return tx
			}
			var late, soon pgx.Tx
			if tc.newest {
				soon, late = begin(), begin()
			} else {
				late, soon = begin(), begin()
			}
			for id, tx := range []pgx.Tx{late, soon} {
				if _, err := tx.Exec(ctx, `insert into notes values ($1)`, id+1); err != nil {
					t.Fatal(err)
				}
			}
			var cursor sidebyside.ChangeCursor
			reads := func(what string, want ...string) {
				t.Helper()
				read, err := readChanges(ctx, pool, &cursor)
				if err != nil {
					t.Fatal(err)
				}
				var ids []string
				for _, written := range read {
					ids = append(ids, fmt.Sprint(written.New["id"]))
				}
				if !slices.Equal(ids, want) {
					t.Fatalf("%s answered the rows %q, want %q", what, ids, want)
				}
			}
			reads("a read before either commit")
			if err := soon.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			reads("a read after the row logged second is committed", "2")
			if err := late.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			reads("a read after the row logged first is committed", "1")
			reads("one more read")
		})
	}
}

func TestTheSeedIsCopiedWithoutEndingTheRecordersSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	seedURL := testpg.URL(t)
	recorder, err := pgx.Connect(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = recorder.Close(context.WithoutCancel(ctx)) })
	if _, err := recorder.Exec(ctx, `create table notes (id int primary key); insert into notes values (7)`); err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = admin.Close(context.WithoutCancel(ctx)) })
	seed := recorder.Config().Database
	clones := []string{seed + "_copy_base", seed + "_copy_head"}
	for _, clone := range clones {
		testcleanup.Add(t, func() { _ = dropDatabase(context.WithoutCancel(ctx), admin, clone) })
	}
	if err := cloneSeed(ctx, admin, seedURL, seed, clones...); err != nil {
		t.Fatal(err)
	}
	if _, err := recorder.Exec(ctx, `insert into notes values (8)`); err != nil {
		t.Fatalf("the recorder's session on the seed no longer serves: %v", err)
	}
	for _, clone := range clones {
		address, err := databaseURL(seedURL, clone)
		if err != nil {
			t.Fatal(err)
		}
		copied, err := pgx.Connect(ctx, address)
		if err != nil {
			t.Fatal(err)
		}
		var ids []int
		rows, err := copied.Query(ctx, `select id from notes order by id`)
		if err == nil {
			ids, err = pgx.CollectRows(rows, pgx.RowTo[int])
		}
		_ = copied.Close(ctx)
		if err != nil || len(ids) != 1 || ids[0] != 7 {
			t.Fatalf("the copy %s holds %v (%v), want the seed's one row, 7", clone, ids, err)
		}
	}
}

// A row of the graph names the event that wrote it by the event's id, and no foreign key says so. Each side
// numbers its own events, so the number is held to the event it names on that side: 0 names none.
func TestARowThatNamesAnEventWithoutAForeignKeyIsHeldToThatEvent(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	if _, err := pool.Exec(t.Context(), `
		create table events (id bigserial primary key, issue_key text, seq int not null, type text not null);
		create table graph_tuples (seq bigserial primary key, kind text not null, source_event bigint not null)`); err != nil {
		t.Fatal(err)
	}
	shapes, err := tableShapes(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	wrote := func(first, names int) []comparison.Change {
		return []comparison.Change{
			{Table: "events", Op: "INSERT", New: row("id", first, "issue_key", "ACME-1", "seq", 4, "type", "ask.answered")},
			{Table: "events", Op: "INSERT", New: row("id", first+1, "issue_key", "ACME-1", "seq", 5, "type", "ask.edited")},
			{Table: "graph_tuples", Op: "INSERT", New: row("seq", 9, "kind", "answer", "source_event", names)},
		}
	}
	const column = "table graph_tuples column source_event"
	namedOnly(t, onePlainRequest().Rows(shapes, wrote(41, 41), wrote(57, 57)))
	namedOnly(t, onePlainRequest().Rows(shapes, wrote(41, 41), wrote(57, 58)), column)
	namedOnly(t, onePlainRequest().Rows(shapes, wrote(41, 41), wrote(57, 0)), column)
	namedOnly(t, onePlainRequest().Rows(shapes, wrote(41, 0), wrote(57, 0)))
}

// A transaction's id stands in a column of a type of its own, or in a number that txid_current() fills. A
// trigger can write such a number below 0, to say something else of the same transaction.
func TestARowThatHoldsItsTransactionsIDIsTheSameRowOnBothSides(t *testing.T) {
	t.Parallel()
	pool, err := pgxpool.New(t.Context(), testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	if _, err := pool.Exec(t.Context(), `
		create table typed (writer xid8 not null default pg_current_xact_id(), project text not null, primary key (writer, project));
		create table numbered (writer bigint not null default txid_current(), project text not null, primary key (writer, project))`); err != nil {
		t.Fatal(err)
	}
	shapes, err := tableShapes(t.Context(), pool)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"typed", "numbered"} {
		wrote := func(writer int) []comparison.Change {
			return []comparison.Change{{Table: table, Op: "INSERT", New: row("writer", writer, "project", "ACME")}}
		}
		namedOnly(t, onePlainRequest().Rows(shapes, wrote(41), wrote(57)))
		namedOnly(t, onePlainRequest().Rows(shapes, wrote(-41), wrote(-57)))
		namedOnly(t, onePlainRequest().Rows(shapes, wrote(-41), wrote(57)), "table "+table, "table "+table)
		namedOnly(t, onePlainRequest().Rows(shapes, slices.Concat(wrote(41), wrote(-41)), slices.Concat(wrote(57), wrote(-58))), "table "+table+" column writer")
	}
}

// A trigger on a partitioned table runs as each partition's own. A row logged under the partition's name
// has no key the run knows, and the report says that no request changed the table.
func TestARowOfAPartitionIsLoggedUnderItsTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	if _, err := pool.Exec(ctx, `create table trees (sum text, version int, primary key (sum, version)) partition by range (version);
		create table trees_one partition of trees for values from (1) to (2)`); err != nil {
		t.Fatal(err)
	}
	watched, err := sidebyside.InstallChangeLog(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into trees values ('a', 1); update trees set sum = 'b'; delete from trees`); err != nil {
		t.Fatal(err)
	}
	var cursor sidebyside.ChangeCursor
	changes, err := readChanges(ctx, pool, &cursor)
	if err != nil {
		t.Fatal(err)
	}
	var logged []string
	for _, written := range changes {
		logged = append(logged, written.Op+" "+written.Table)
	}
	if want := []string{"INSERT trees", "UPDATE trees", "DELETE trees"}; !slices.Equal(logged, want) || !slices.Equal(watched, []string{"trees"}) {
		t.Errorf("the log holds %q of the tables %q, want %q of trees", logged, watched, want)
	}
}

func TestAColumnOfTimesIsKnownByItsType(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, err := pgxpool.New(ctx, testpg.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, pool.Close)
	if _, err := pool.Exec(ctx, `create table asks (id int primary key, title text, due_on date, held jsonb, expires_at timestamptz, gone_at timestamptz);
		alter table asks drop column gone_at; create schema aside; create table aside.kept (made_at timestamptz)`); err != nil {
		t.Fatal(err)
	}
	times, err := sidebyside.TimeColumns(ctx, pool)
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]bool{"asks.expires_at": true}; !maps.Equal(times, want) {
		t.Errorf("the columns of times are %v, want %v", times, want)
	}
}
