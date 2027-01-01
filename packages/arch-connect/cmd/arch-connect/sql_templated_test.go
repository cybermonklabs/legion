package main

import (
	"slices"
	"strings"
	"testing"
)

// A name the statement's own WITH defines is never a table, and a WITH in a runtime piece is
// one the template cannot show: in a statement template, a name neither the store's migrations
// nor any statement of the code creates draws no table line. The pieces that hid a WITH in
// Dispatch: a package variable (messages.go:1180 reads roots, agentConversationRootsCTE defines
// it), a parameter (record/store.go:778 reads released, which releasedTrees' callers define) and
// two branches joined apart (write_recipients.go:628 reads thread in a text whose other branch
// lacks the WITH). A table the migrations or the code create stays, a write target stays (a WITH
// name is never one), and a statement the code gives whole keeps what the parser gives.
func TestSQLTemplateNameNothingCreatesIsNoTable(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/templates.go": `package app

import (
	"context"
	"database/sql"
	"os"

	"example.org/fixture/store"
)

var rootsCTE = "with roots as (select id from widgets" + os.Getenv("ROOTS_FILTER") + ") "

func releasedTrees(ctx context.Context, tx *sql.Tx, release string) error {
	_, err := tx.QueryContext(ctx, release+" select id from released")
	return err
}

func Reads(ctx context.Context, st *store.Store, flag bool, x string) error {
	return st.InTx(ctx, func(tx *sql.Tx) error {
		tx.QueryContext(ctx, rootsCTE+"select id from roots")
		releasedTrees(ctx, tx, "with released as (select id from widgets)")
		prefix, where := "", "id = $1"
		if flag {
			prefix, where = "with thread as (select id from widgets) ", "id in (select id from thread)"
		}
		tx.QueryContext(ctx, prefix+"select id from gadgets where "+where, x)
		tx.ExecContext(ctx, "create temporary table scratch (id int)")
		tx.QueryContext(ctx, "select id from scratch, widgets where id = "+x)
		tx.ExecContext(ctx, "insert into ledger select id from widgets where id = "+x)
		_, err := tx.QueryContext(ctx, "select id from mystery")
		return err
	})
}
`}))
	rows := w.sql()
	only := func(expr, name string) {
		t.Helper()
		r := rowAt(t, rows, expr)
		if len(r.Via) != 1 || r.Via[0].Role != "call" || r.Via[0].Name != "" ||
			!strings.Contains(r.Via[0].Open, "a runtime piece of the template may define each name it reads in a WITH clause") ||
			!strings.Contains(r.Via[0].How, "the statement template names "+name+" (read), which neither this store's migrations nor any statement of the code creates") {
			t.Errorf("%s: a template whose only name (%s) nothing creates is a call with no table: %+v", expr, name, r.Via)
		}
	}
	only(`tx.QueryContext(ctx, rootsCTE+"select id from roots")`, "roots")
	only(`tx.QueryContext(ctx, release+" select id from released")`, "released")
	thread := rowAt(t, rows, `tx.QueryContext(ctx, prefix+"select id from gadgets where "+where, x)`)
	if got := uses(thread); !slices.Equal(got, []string{"read gadgets", "read widgets"}) || !strings.Contains(thread.Via[0].How, "names thread (read)") {
		t.Errorf("a CTE read in a text whose branch lacks the WITH draws no line: %v %+v", got, thread.Via)
	}
	if got := uses(rowAt(t, rows, `tx.QueryContext(ctx, "select id from scratch, widgets where id = "+x)`)); !slices.Equal(got, []string{"read scratch", "read widgets"}) {
		t.Errorf("a table the code creates stays a table in a template: %v", got)
	}
	if got := uses(rowAt(t, rows, `tx.ExecContext(ctx, "insert into ledger select id from widgets where id = "+x)`)); !slices.Equal(got, []string{"read widgets", "write ledger"}) {
		t.Errorf("a write target is never a WITH name, so it stays in a template: %v", got)
	}
	if got := uses(rowAt(t, rows, `tx.QueryContext(ctx, "select id from mystery")`)); !slices.Equal(got, []string{"read mystery"}) {
		t.Errorf("a statement the code gives whole keeps what the parser gives: %v", got)
	}
}
