package main

import (
	"slices"
	"strings"
	"testing"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

// A sequence the store's migrations create is no table (Dispatch's raiseIDs,
// events/raise_ids.go:73, reads public.events_id_seq, which the baseline creates with CREATE
// SEQUENCE and gives to events.id with OWNED BY, and which is no read-only table). A
// statement that names only sequences is a call with no table; a statement's tables keep their
// vias and name the sequences in their how. The sequences come from CREATE SEQUENCE, serial
// columns, identity columns with or without SEQUENCE NAME; a dropped one is gone.
func TestSQLSequenceIsNoTable(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{
		"store/migrations/20260401000000_counters.up.sql": "create sequence public.counter_seq;\n" +
			"alter sequence public.counter_seq owned by public.widgets.id;\n" +
			"create table tickets (id bigserial primary key, n int);\n" +
			"create table marks (id bigint generated always as identity (sequence name public.marks_ids), v int);\n" +
			"alter table widgets add column k int;\n" +
			"alter table widgets alter column k add generated always as identity;\n" +
			"create sequence gone_seq;\n" +
			"drop sequence gone_seq;\n",
		"app/counters.go": `package app

import (
	"context"
	"database/sql"

	"example.org/fixture/store"
)

func Raise(ctx context.Context, st *store.Store) error {
	return st.InTx(ctx, func(tx *sql.Tx) error {
		tx.ExecContext(ctx, "select setval('public.counter_seq', 5) from public.counter_seq where last_value < 5")
		tx.ExecContext(ctx, "select last_value from tickets_id_seq, widgets")
		tx.ExecContext(ctx, "select last_value from marks_ids")
		tx.ExecContext(ctx, "select last_value from widgets_k_seq")
		_, err := tx.ExecContext(ctx, "select last_value from gone_seq")
		return err
	})
}
`}))
	rows := w.sql()
	only := func(expr, sequence, owner string) {
		t.Helper()
		r := rowAt(t, rows, expr)
		if len(r.Via) != 1 || r.Via[0].Name != "" || r.Via[0].Role != "call" || r.Via[0].Store != "store" ||
			!strings.Contains(r.Via[0].Open, "names only sequences this store's migrations create") ||
			!strings.Contains(r.Via[0].How, "sequence: the statement names "+sequence+" (") ||
			!strings.Contains(r.Via[0].How, "created at store/migrations/20260401000000_counters.up.sql:") ||
			!strings.Contains(r.Via[0].How, "owned by "+owner) {
			t.Errorf("%s: a statement that names only sequence %s (owned by %s) is a call with no table: %+v", expr, sequence, owner, r.Via)
		}
	}
	only(`tx.ExecContext(ctx, "select setval('public.counter_seq', 5) from public.counter_seq where last_value < 5")`, "counter_seq", "widgets.id")
	only(`tx.ExecContext(ctx, "select last_value from marks_ids")`, "marks_ids", "marks.id")
	only(`tx.ExecContext(ctx, "select last_value from widgets_k_seq")`, "widgets_k_seq", "widgets.k")
	mixed := rowAt(t, rows, `tx.ExecContext(ctx, "select last_value from tickets_id_seq, widgets")`)
	if got := uses(mixed); !slices.Equal(got, []string{"read widgets"}) || !strings.Contains(mixed.Via[0].How, "tickets_id_seq (") || !strings.Contains(mixed.Via[0].How, "owned by tickets.id") {
		t.Errorf("a statement's tables keep their vias and name its sequences in their how: %v %+v", got, mixed.Via)
	}
	if got := uses(rowAt(t, rows, `tx.ExecContext(ctx, "select last_value from gone_seq")`)); !slices.Equal(got, []string{"read gone_seq"}) {
		t.Errorf("a dropped sequence is no longer the store's sequence: %v", got)
	}
}

// PostgreSQL names the sequence of a serial or identity column that names none
// table_column_seq, cutting the longer name until it fits in 63 bytes, and adds a number to the
// label while the name is taken.
func TestSQLImplicitSequenceNameIsPostgreSQLs(t *testing.T) {
	s := &sqlStores{owners: map[string]map[string]string{"st": {"t_c_seq": "m.sql"}}, sequences: map[string]map[string]*sqlSequence{"st": {}}}
	long := strings.Repeat("a", 60)
	for _, c := range []struct{ schema, table, column, want string }{
		{"", "tickets", "id", "tickets_id_seq"},
		{"public", "tickets", "id", "tickets_id_seq"},
		{"audit", "tickets", "id", "audit.tickets_id_seq"},
		{"", long, "id", strings.Repeat("a", 56) + "_id_seq"},
		{"", "t", "c", "t_c_seq1"},
	} {
		if got := s.sqlImplicitSequence("st", &pgquery.RangeVar{Schemaname: c.schema, Relname: c.table}, c.column); got != c.want {
			t.Errorf("%s.%s.%s: %q, want %q", c.schema, c.table, c.column, got, c.want)
		}
	}
}
