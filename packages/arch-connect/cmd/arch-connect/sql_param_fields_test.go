package main

import (
	"slices"
	"testing"
)

// A statement read from a field of the struct a function is passed is the statement each
// caller's struct holds, resolved where the caller builds it, not any value the program stores
// into that field (Dispatch's writeStatement.exec, docs/append_writes.go:247, is
// called only with updateOwedStatement's struct, which settlementPendingStatement builds with an
// insert into doc_settlements_pending, so its row does not name the tables of every writeStatement
// literal in the package). The row is at the caller's call, as for a statement passed as a
// parameter; a field passed on to a helper (write's writeExec) and a pointer receiver resolve the
// same way. A struct whose builder no caller's call reaches keeps the old resolution.
func TestSQLStatementFieldOfAParameterIsTheCallersStruct(t *testing.T) {
	w := fixtureFiles(t, storeWith(map[string]string{"app/statements.go": `package app

import (
	"context"
	"database/sql"
	"errors"

	"example.org/fixture/store"
)

type writeStatement struct {
	sql  string
	args []any
	what string
}

func (s writeStatement) exec(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, s.sql, s.args...)
	return err
}

func (s writeStatement) write(ctx context.Context, tx *sql.Tx) error {
	return writeExec(ctx, tx, s.what, s.sql)
}

func writeExec(ctx context.Context, tx *sql.Tx, what, statement string) error {
	_, err := tx.ExecContext(ctx, statement)
	return err
}

func settle(rooms []string, ok bool) (writeStatement, error) {
	if !ok {
		return writeStatement{}, errors.New("no rooms")
	}
	return writeStatement{sql: "insert into widgets (id) select 1", args: []any{rooms}, what: "settle"}, nil
}

func owed(room string) (writeStatement, error) { return settle([]string{room}, true) }

func other() writeStatement { return writeStatement{sql: "delete from gadgets", what: "other"} }

type ptrStatement struct{ sql string }

func (s *ptrStatement) run(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, s.sql)
	return err
}

var unused = &ptrStatement{sql: "truncate gadgets"}

type service struct{ query string }

func newService() *service { return &service{query: "select id from widgets where id = 3"} }

func (s *service) read(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.QueryContext(ctx, s.query)
	return err
}

type holder struct{ svc *service }

var held = &holder{svc: newService()}

func Serve(ctx context.Context, st *store.Store, h *holder) error {
	return st.InTx(ctx, func(tx *sql.Tx) error { return h.svc.read(ctx, tx) })
}

func Rebuild(ctx context.Context, st *store.Store) error {
	return st.InTx(ctx, func(tx *sql.Tx) error {
		o, err := owed("r")
		if err != nil {
			return err
		}
		if err := o.exec(ctx, tx); err != nil {
			return err
		}
		if err := (&ptrStatement{sql: "update widgets set id = 2"}).run(ctx, tx); err != nil {
			return err
		}
		return other().write(ctx, tx)
	})
}
`}))
	rows := w.sql()
	for _, c := range []struct {
		expr, name string
		want       []string
	}{
		{`o.exec(ctx, tx)`, "insert into widgets (id) select 1", []string{"write widgets"}},
		{`(&ptrStatement{sql: "update widgets set id = 2"}).run(ctx, tx)`, "update widgets set id = 2", []string{"write widgets"}},
		{`other().write(ctx, tx)`, "delete from gadgets", []string{"write gadgets"}},
	} {
		r := rowAt(t, rows, c.expr)
		if got := uses(r); !slices.Equal(got, c.want) || r.Name != c.name {
			t.Errorf("%s: name %q via %v, want the caller's struct's statement %q with %v (%+v)", c.expr, r.Name, got, c.name, c.want, r.Via)
		}
	}
	if r := rowAt(t, rows, `tx.QueryContext(ctx, s.query)`); !slices.Equal(uses(r), []string{"read widgets"}) {
		t.Errorf("a long-held struct's field keeps the statement stored there: %+v", r.Via)
	}
	for _, r := range rows {
		if e := r.From[0].Expr; e == `tx.ExecContext(ctx, s.sql, s.args...)` || e == `tx.ExecContext(ctx, s.sql)` || e == `h.svc.read(ctx, tx)` {
			t.Errorf("the field's statement is resolved at its callers, so the helper's own call is no row: %+v", r)
		}
	}
}
