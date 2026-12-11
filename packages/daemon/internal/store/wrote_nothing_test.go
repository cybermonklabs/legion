package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestAReadWriteTransactionThatWroteNothingIsLoggedOncePerStack(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	logged := captureLog(t, pool)
	ctx := context.Background()
	read := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select 1")
		return err
	}
	for range 2 {
		if err := Transact(ctx, pool, read); err != nil {
			t.Fatal(err)
		}
	}
	if err := Transact(ctx, pool, read); err != nil {
		t.Fatal(err)
	}
	const message = "legion: a read-write transaction committed having written nothing; open it read-only"
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d log lines, want 2: %s", len(lines), logged.String())
	}
	for _, line := range lines {
		if !strings.Contains(line, "level=WARN") || !strings.Contains(line, message) || !strings.Contains(line, "stack=") {
			t.Fatalf("missing warning or stack: %s", line)
		}
	}
	if err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "create temporary table wrote_nothing_test (id integer)")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(logged.String(), message) != 2 {
		t.Fatalf("write transaction logged a warning: %s", logged.String())
	}
}

type cancelAfterID struct{ cancel context.CancelFunc }
type idQuery struct{}

func (c cancelAfterID) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_current_xact_id_if_assigned") {
		return context.WithValue(ctx, idQuery{}, true)
	}
	return ctx
}

func (c cancelAfterID) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(idQuery{}) != nil {
		c.cancel()
	}
}

func TestAReadWriteTransactionThatDoesNotCommitIsNotLogged(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	pool := statementTracedStore(t, migratedStore(t), cancelAfterID{cancel: cancel}).Pool()
	logged := captureLog(t, pool)
	err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select 1")
		return err
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("transaction = %v, want cancellation", err)
	}
	if strings.Contains(logged.String(), "committed having written nothing") {
		t.Fatalf("a transaction that did not commit was logged: %s", logged.String())
	}
}

func TestAFailedCommitOfAReadWriteTransactionIsNotLogged(t *testing.T) {
	t.Parallel()
	rig := newCommitRig(t)
	logged := captureLog(t, rig.pool)
	fired := rig.fault.Cut("select 1", testdb.CutBeforeCommit)
	done := rig.transact(context.Background(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select 1")
		return err
	})
	testdb.Met(t, fired)
	_ = returned(t, done)
	if strings.Contains(logged.String(), "committed having written nothing") {
		t.Fatalf("a commit cut before it landed was logged: %s", logged.String())
	}
}

//go:noinline
func noWriteForwarder(ctx context.Context, pool *Pool) error {
	return Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select 1")
		return err
	})
}

//go:noinline
func noWriteCallerA(ctx context.Context, pool *Pool) error { return noWriteForwarder(ctx, pool) }

//go:noinline
func noWriteCallerB(ctx context.Context, pool *Pool) error { return noWriteForwarder(ctx, pool) }

func TestNoWriteWarningsArePerPoolAndIdentifyCallers(t *testing.T) {
	t.Parallel()
	first, second := migratedStore(t).Pool(), migratedStore(t).Pool()
	firstLog, secondLog := captureLog(t, first), captureLog(t, second)
	for _, pool := range []*Pool{first, second} {
		if err := noWriteCallerA(context.Background(), pool); err != nil {
			t.Fatal(err)
		}
	}
	if err := noWriteCallerB(context.Background(), first); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, text string
		want       int
		callers    []string
	}{
		{"first", firstLog.String(), 2, []string{"noWriteCallerA", "noWriteCallerB"}},
		{"second", secondLog.String(), 1, []string{"noWriteCallerA"}},
	} {
		if n := strings.Count(row.text, "committed having written nothing"); n != row.want {
			t.Errorf("%s pool logged %d warnings, want %d: %s", row.name, n, row.want, row.text)
		}
		for _, caller := range row.callers {
			if !strings.Contains(row.text, caller) {
				t.Errorf("%s pool stack does not name %s: %s", row.name, caller, row.text)
			}
		}
	}
}
