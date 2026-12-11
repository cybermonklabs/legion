package store

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"runtime"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestAReadWriteTransactionThatWroteNothingIsLoggedOncePerStack(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	logs := captureLog(t, pool)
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
	const message = "legion: a read-write transaction committed without writing; a candidate for a read-only transaction or a read before its write"
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if n := logged(logs, message); n != 2 {
		t.Fatalf("got %d warning lines, want 2: %s", n, logs.String())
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
	if logged(logs, message) != 2 {
		t.Fatalf("write transaction logged a warning: %s", logs.String())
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
	if strings.Contains(err.Error(), "read the transaction's id") {
		t.Fatalf("cancellation arrived during the ID read: %v", err)
	}
	if strings.Contains(logged.String(), "committed without writing") {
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
	if got := returned(t, done); got.err != nil {
		t.Fatalf("the lost commit reply of a transaction with no ID = %v, want nil", got.err)
	}
	if strings.Contains(logged.String(), "committed without writing") {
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
		if n := strings.Count(row.text, "committed without writing"); n != row.want {
			t.Errorf("%s pool logged %d warnings, want %d: %s", row.name, n, row.want, row.text)
		}
		for _, caller := range row.callers {
			if !strings.Contains(row.text, caller) {
				t.Errorf("%s pool stack does not name %s: %s", row.name, caller, row.text)
			}
		}
	}
}

func TestASeenNoWriteStackAllocatesNothing(t *testing.T) {
	// Not parallel: testing.AllocsPerRun changes GOMAXPROCS.
	pool := &Pool{wroteNothing: refusalSites{seen: map[[refusalDepth]uintptr]struct{}{}}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	var stack [refusalDepth]uintptr
	runtime.Callers(0, stack[:])
	pool.logWroteNothing(&stack)
	if got := testing.AllocsPerRun(100, func() { local := stack; pool.logWroteNothing(&local) }); got != 0 {
		t.Fatalf("seen stack allocates %v times, want 0", got)
	}
}

func TestANonPoolTransactionThatWroteNothingIsLogged(t *testing.T) {
	// Not parallel: it installs the default logger used for a raw pgx pool.
	var output testlog.Buffer
	old, writer, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&output, nil)))
	t.Cleanup(func() {
		slog.SetDefault(old)
		log.SetOutput(writer)
		log.SetFlags(flags)
		nonPoolNoWriteSites.Lock()
		defer nonPoolNoWriteSites.Unlock()
		for stack := range nonPoolNoWriteSites.seen {
			frames := runtime.CallersFrames(stack[:])
			for {
				frame, more := frames.Next()
				if strings.HasSuffix(frame.Function, ".TestANonPoolTransactionThatWroteNothingIsLogged") {
					delete(nonPoolNoWriteSites.seen, stack)
					break
				}
				if !more {
					break
				}
			}
		}
	})
	raw := migratedStore(t).Pool().pool
	if err := Transact(context.Background(), raw, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select 1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "committed without writing") {
		t.Fatalf("raw pool transaction has no warning: %s", output.String())
	}
}

func TestNonPoolTransactionRestoresTheDefaultLogger(t *testing.T) {
	// Not parallel: the default logger and log output are process-wide.
	previous, writer, flags := slog.Default(), log.Writer(), log.Flags()
	var later testlog.Buffer
	log.SetOutput(&later)
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetFlags(flags)
	})
	t.Run("non-pool transaction", TestANonPoolTransactionThatWroteNothingIsLogged)
	slog.Warn("later default logger warning")
	if !strings.Contains(later.String(), "later default logger warning") {
		t.Fatalf("a later warning did not reach the original log output: %q", later.String())
	}
	t.Logf("later warning reached the restored logger: %s", later.String())
}
