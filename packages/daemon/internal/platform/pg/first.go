package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

var ErrFirstUnsent = errors.New("platform/pg: declared first statements can be sent only by a write that begins on this layer")

type firstKey struct{}

type firstState struct {
	statements []Statement
	opened     []CommandTag
	row        *firstRow
}

// firstRow is the statement a WriteRow sends in its opening batch, after BEGIN and before the read
// of the transaction's ID, and the destinations the opening scans its one row into.
type firstRow struct {
	statement Statement
	dest      []any
}

func WithFirst(ctx context.Context, statements ...Statement) context.Context {
	return context.WithValue(ctx, firstKey{}, &firstState{statements: statements})
}

func Opened(ctx context.Context) []CommandTag {
	if state := firstStateOf(ctx); state != nil {
		return state.opened
	}
	return nil
}

func firstOf(ctx context.Context) []Statement {
	if state := firstStateOf(ctx); state != nil {
		return state.statements
	}
	return nil
}

func firstStateOf(ctx context.Context) *firstState {
	state, _ := ctx.Value(firstKey{}).(*firstState)
	return state
}

func firstRowOf(ctx context.Context) *firstRow {
	if state := firstStateOf(ctx); state != nil {
		return state.row
	}
	return nil
}

func withOpened(ctx context.Context, opened []CommandTag) context.Context {
	if opened == nil {
		if state := firstStateOf(ctx); state == nil || (state.statements == nil && state.opened == nil && state.row == nil) {
			return ctx
		}
	}
	return context.WithValue(ctx, firstKey{}, &firstState{opened: opened})
}

func withoutFirst(ctx context.Context) context.Context {
	return context.WithValue(ctx, firstKey{}, (*firstState)(nil))
}

func admitFirst(statements []Statement) error {
	for _, s := range statements {
		if err := s.refusal(); err != nil {
			return err
		}
		if s.kind != KindWrite && s.kind != KindLock {
			return fmt.Errorf("platform/pg: a declared first statement is a %s or a %s, not a %s", KindWrite, KindLock, s.kind)
		}
	}
	return nil
}

// WriteRow runs s as the whole of a write transaction and scans its one row into dest. BEGIN, s
// and the read of the transaction's ID go to the server in one batch under one Sync, so the row and
// the ID come back in one round trip; COMMIT is sent only after both are in hand, as a lost COMMIT
// reply needs the ID. It commits exactly what Write commits with a function that runs
// tx.QueryRow(ctx, s).Scan(dest...): an error from s or its scan, no row included, ends the
// transaction without a commit and comes back as that error. Inside a transaction that is already
// writing, it joins that transaction as Write does.
func (p *Pool) WriteRow(ctx context.Context, s Statement, dest ...any) error {
	if err := s.refusal(); err != nil {
		return err
	}
	if s.kind != KindWrite {
		return fmt.Errorf("platform/pg: WriteRow sends a %s, not a %s", KindWrite, s.kind)
	}
	if open := scopeOf(ctx); open != nil && open.writing.Load() {
		return p.Write(ctx, func(ctx context.Context, tx Tx) error {
			return tx.QueryRow(ctx, s).Scan(dest...)
		})
	}
	declared := context.WithValue(ctx, firstKey{}, &firstState{statements: firstOf(ctx), row: &firstRow{statement: s, dest: dest}})
	return p.transact(declared, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(context.Context, Tx) error { return nil })
}
