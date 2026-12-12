package pg

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// sentTracer records the text of each statement a connection of the pool sends: a query (Exec,
// Query, QueryRow, BEGIN and COMMIT among them), each query of a batch when the batch is sent, and
// a COPY as "copy <table>".
type sentTracer struct {
	mu   sync.Mutex
	sent []string
}

func (s *sentTracer) add(sql string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sql)
}

// with is each text sent so far that holds part.
func (s *sentTracer) with(part string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []string
	for _, sql := range s.sent {
		if strings.Contains(sql, part) {
			found = append(found, sql)
		}
	}
	return found
}

func (s *sentTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.add(data.SQL)
	return ctx
}

func (s *sentTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sentTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		s.add(query.SQL)
	}
	return ctx
}

func (s *sentTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *sentTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *sentTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	s.add("copy " + data.TableName.Sanitize())
	return ctx
}

func (s *sentTracer) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

// tracedPool is a pool on a database of its own whose every connection reports to the tracer it
// returns, with a table statement_probe (id int).
func tracedPool(t *testing.T, prefix string) (*Pool, *sentTracer) {
	t.Helper()
	ctx := context.Background()
	sent := &sentTracer{}
	pool, err := Open(ctx, testdb.Database(t, prefix), WithTracer(sent))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.ExecText(ctx, "create table statement_probe (id int)"); err != nil {
		t.Fatal(err)
	}
	return pool, sent
}

// probeRows is the number of rows of statement_probe.
func probeRows(t *testing.T, pool *Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRowText(context.Background(), "select count(*) from statement_probe").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// writeCase is one way a transaction sends a statement of class Write or Copy, each text marked
// with marker, so the tracer tells one run from another.
type writeCase struct {
	name, class string
	run         func(ctx context.Context, tx Tx) error
}

func writeCases(marker string) []writeCase {
	return []writeCase{
		{"Exec of a write", "write", func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, Write("insert into statement_probe values (1) /* "+marker+" */"))
			return err
		}},
		{"Query of a write", "write", func(ctx context.Context, tx Tx) error {
			rows, err := tx.Query(ctx, Write("insert into statement_probe values (2) returning id /* "+marker+" */"))
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}},
		{"Query of a select that locks rows", "write", func(ctx context.Context, tx Tx) error {
			rows, err := tx.Query(ctx, Write("select id from statement_probe for update /* "+marker+" */"))
			if err != nil {
				return err
			}
			rows.Close()
			return rows.Err()
		}},
		{"QueryRow of a write", "write", func(ctx context.Context, tx Tx) error {
			var id int
			return tx.QueryRow(ctx, Write("insert into statement_probe values (3) returning id /* "+marker+" */")).Scan(&id)
		}},
		{"CopyFrom", "copy", func(ctx context.Context, tx Tx) error {
			_, err := tx.CopyFrom(ctx, Identifier{"statement_probe"}, []string{"id"}, pgx.CopyFromRows([][]any{{4}}))
			return err
		}},
		{"SendBatch of a batch that holds a write", "batch that holds a write", func(ctx context.Context, tx Tx) error {
			var b Batch
			b.Queue(Read("select 1 /* " + marker + " */"))
			b.Queue(Write("insert into statement_probe values (5) /* " + marker + " */"))
			results := tx.SendBatch(ctx, &b)
			_, err := results.Exec()
			if _, second := results.Exec(); err == nil {
				err = second
			}
			return errors.Join(err, results.Close())
		}},
	}
}

func TestAReadOnlyTransactionRefusesAWriteStatementBeforeItIsSent(t *testing.T) {
	t.Parallel()
	// The transactions count in facts, so the fact lock among the statements a read-only transaction
	// admits may be sent (errFactLockClass).
	ctx := Track(context.Background(), ClassFacts)
	pool, sent := tracedPool(t, "legion_pg_statement")

	refusedIn := func(t *testing.T, how string, tx Tx, ctx context.Context) {
		t.Helper()
		if !tx.ReadOnly() {
			t.Fatalf("%s: the transaction is not read-only", how)
		}
		for _, c := range writeCases("refused") {
			err := c.run(ctx, tx)
			if !errors.Is(err, ErrStatementClass) || !strings.Contains(err.Error(), c.class) {
				t.Errorf("%s: %s = %v, want ErrStatementClass naming %q", how, c.name, err, c.class)
			}
		}
		// The transaction is still open and sends the classes it admits.
		for _, s := range []Statement{Read("select 1 /* admitted */"), Observe("select count(*) from pg_locks /* admitted */"), Lock(KeyApplyFact)} {
			if _, err := tx.Exec(ctx, s); err != nil {
				t.Errorf("%s: Exec of a %s = %v, want it sent", how, s.Kind(), err)
			}
		}
	}

	err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
		refusedIn(t, "Pool.Read", tx, ctx)
		return tx.Savepoint(ctx, func(ctx context.Context, tx Tx) error {
			refusedIn(t, "a savepoint of Pool.Read", tx, ctx)
			return nil
		})
	})
	if err != nil {
		t.Fatalf("Pool.Read: %v", err)
	}
	// An old opener's read-only transaction, given the typed API, refuses the same way.
	err = TransactRaw(ctx, begins{pool}, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, raw pgx.Tx) error {
		refusedIn(t, "FromRaw over a read-only transaction", FromRaw(raw, ClassBoot), ctx)
		return nil
	})
	if err != nil {
		t.Fatalf("TransactRaw: %v", err)
	}
	if got := sent.with("refused"); len(got) != 0 {
		t.Fatalf("the server received refused statements: %q", got)
	}
	if got := sent.with(`copy "statement_probe"`); len(got) != 0 {
		t.Fatalf("the server received a refused COPY: %q", got)
	}
	if got := len(sent.with("admitted")); got != 6 {
		t.Fatalf("admitted statements sent = %d, want 6", got)
	}
	if n := probeRows(t, pool); n != 0 {
		t.Fatalf("statement_probe holds %d rows after the refusals, want 0", n)
	}

	// Control: a write transaction sends each of the same statements, and the tracer sees each
	// path, so the refusals above are what kept them from the server.
	err = pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		if tx.ReadOnly() {
			t.Fatal("Pool.Write's transaction is read-only")
		}
		for _, c := range writeCases("control") {
			if err := c.run(ctx, tx); err != nil {
				t.Errorf("Pool.Write: %s = %v, want it sent", c.name, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Pool.Write: %v", err)
	}
	if got := len(sent.with("control")); got != 6 {
		t.Fatalf("control statements sent = %d, want 6 (four queries and a batch of two)", got)
	}
	if got := len(sent.with(`copy "statement_probe"`)); got != 1 {
		t.Fatalf("COPYs sent = %d, want 1", got)
	}
	if n := probeRows(t, pool); n != 5 {
		t.Fatalf("statement_probe holds %d rows after the control, want 5", n)
	}
}

func TestALockStatementTakesOnlyARegistryKey(t *testing.T) {
	t.Parallel()
	// The transaction counts in facts, so the control's fact lock may be sent (errFactLockClass).
	ctx := Track(context.Background(), ClassFacts)
	pool, sent := tracedPool(t, "legion_pg_lock_statement")

	forged := Key{&keyData{id: 99, name: "forged", label: "forged", form: oneFixed, namespace: "1208099",
		scope: transaction, mode: exclusive, sql: "select pg_advisory_xact_lock(1208099) /* forged */"}}
	copied := *KeyApplyFact.keyData
	lookalike := Key{&copied}
	held := func(ctx context.Context, tx Tx) int {
		var n int
		if err := tx.QueryRow(ctx, Observe("select count(*) from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()")).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		for _, c := range []struct {
			name string
			s    Statement
		}{
			{"the zero key", Lock(Key{})},
			{"a key the registry does not hold", Lock(forged)},
			{"a copy of a registry key", Lock(lookalike)},
			{"a selection over a key the registry does not hold", LockEach(forged, 1, []string{"x"})},
		} {
			if _, err := tx.Exec(ctx, c.s); !errors.Is(err, ErrUnknownKey) {
				t.Errorf("%s: Exec = %v, want ErrUnknownKey", c.name, err)
			}
		}
		for _, c := range []struct {
			name string
			s    Statement
		}{
			{"a session key", Lock(KeyMergeRead)},
			{"a key given too few parameters", Lock(KeyHookPromptsMessage, "LEGION-1")},
			{"a key given a parameter it takes none of", Lock(KeyApplyFact, "LEGION-1")},
			{"no engine keys", LockEngineKeys(nil)},
			{"too many engine keys", LockEngineKeys(make([]string, MaxEngineLockKeys+1))},
		} {
			if _, err := tx.Exec(ctx, c.s); err == nil {
				t.Errorf("%s: Exec sent it, want a refusal", c.name)
			}
		}
		if n := held(ctx, tx); n != 0 {
			t.Fatalf("advisory locks held after the refusals = %d, want 0", n)
		}
		// Control: a key of the registry sends the registry's own text and takes the lock.
		if _, err := tx.Exec(ctx, Lock(KeyApplyFact)); err != nil {
			t.Fatalf("Lock(KeyApplyFact): %v", err)
		}
		if _, err := tx.Exec(ctx, Lock(KeyIntakeGiveUpNotice, "INFRA")); err != nil {
			t.Fatalf("Lock(KeyIntakeGiveUpNotice): %v", err)
		}
		if n := held(ctx, tx); n != 2 {
			t.Fatalf("advisory locks held = %d, want 2", n)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Pool.Write: %v", err)
	}
	if got := sent.with("pg_advisory"); !slices.Equal(got, []string{takeApplyFact, takeGiveUp}) {
		t.Fatalf("lock statements sent = %q, want the registry's two texts %q", got, []string{takeApplyFact, takeGiveUp})
	}
	if got := sent.with("1208099"); len(got) != 0 {
		t.Fatalf("the forged key's text was sent: %q", got)
	}

	for _, row := range []struct {
		key  Key
		args []any
	}{
		{KeyOutboxLifecycle, []any{1, []string{"x"}}},
		{KeyOutboxCatchUp, []any{1, "x"}},
	} {
		if statement := LockEach(row.key, row.args...); statement.Kind() != KindLock || statement.err != nil {
			t.Errorf("LockEach(%s) = %+v, want an admitted lock", row.key.Name(), statement)
		}
	}
	if statement := LockEach(KeyApplyFact); statement.err == nil {
		t.Error("LockEach accepted a key without a registered per-row statement")
	}
	if statement := LockEngineKeys([]string{"global"}); statement.Kind() != KindLock || statement.err != nil {
		t.Errorf("LockEngineKeys = %+v, want an admitted lock", statement)
	}
}

// The fact lock (KeyApplyFact) is the one registry key whose connection class matters: TakeLock
// refuses it on a connection that does not count in facts, and a typed transaction refuses its Lock
// statement the same way, before it sends anything: alone, in a batch, in a savepoint, through
// FromRaw, and in a write joined to an opener's transaction. The class FromRaw or a joined write's
// context names does not unlock it: the class of the connection the opener was handed decides.
func TestATypedFactLockIsSentOnlyOnAConnectionCountedInFacts(t *testing.T) {
	t.Parallel()
	pool, sent := tracedPool(t, "legion_pg_typed_fact_lock")
	exec := func(ctx context.Context, tx Tx) error {
		_, err := tx.Exec(ctx, Lock(KeyApplyFact))
		return err
	}
	query := func(ctx context.Context, tx Tx) error {
		rows, err := tx.Query(ctx, Lock(KeyApplyFact))
		if err != nil {
			return err
		}
		rows.Close()
		return rows.Err()
	}
	queryRow := func(ctx context.Context, tx Tx) error {
		var void any
		return tx.QueryRow(ctx, Lock(KeyApplyFact)).Scan(&void)
	}
	// Each path runs in an opener whose context is ctx, which names the class its connection counts
	// in.
	inWrite := func(send func(ctx context.Context, tx Tx) error) func(ctx context.Context) error {
		return func(ctx context.Context) error { return pool.Write(ctx, send) }
	}
	inRaw := func(send func(ctx context.Context, tx Tx) error) func(ctx context.Context) error {
		return func(ctx context.Context) error {
			return TransactRaw(ctx, begins{pool}, pgx.TxOptions{}, func(ctx context.Context, raw pgx.Tx) error {
				return send(ctx, FromRaw(raw, ClassFacts))
			})
		}
	}
	paths := map[string]func(ctx context.Context) error{
		"Exec": inWrite(exec),
		"a batch": inWrite(func(ctx context.Context, tx Tx) error {
			var b Batch
			b.Queue(Read("select 1 /* fact batch */"))
			b.Queue(Lock(KeyApplyFact))
			results := tx.SendBatch(ctx, &b)
			_, err := results.Exec()
			if _, second := results.Exec(); err == nil {
				err = second
			}
			return errors.Join(err, results.Close())
		}),
		"Exec in a savepoint": inWrite(func(ctx context.Context, tx Tx) error {
			return tx.Savepoint(ctx, exec)
		}),
		"Exec through FromRaw":     inRaw(exec),
		"Query through FromRaw":    inRaw(query),
		"QueryRow through FromRaw": inRaw(queryRow),
		"Exec in a write in facts joined to the opener": inWrite(func(ctx context.Context, _ Tx) error {
			return pool.Write(InClass(ctx, ClassFacts), exec)
		}),
	}
	for _, class := range []Class{ClassAPI, ClassUnmarked} {
		for name, run := range paths {
			if err := run(Track(context.Background(), class)); !errors.Is(err, errFactLockClass) {
				t.Errorf("%s in a transaction counted in %s = %v, want errFactLockClass", name, class, err)
			}
		}
	}
	if got := sent.with("apply_fact"); len(got) != 0 {
		t.Fatalf("the fact lock was sent on a connection not counted in facts: %q", got)
	}
	if got := sent.with("fact batch"); len(got) != 0 {
		t.Fatalf("a refused batch sent its statements: %q", got)
	}

	// Control: on a connection counted in facts, each path sends the registry's fact lock.
	for name, run := range paths {
		if err := run(Track(context.Background(), ClassFacts)); err != nil {
			t.Errorf("%s in a transaction counted in facts = %v, want it sent", name, err)
		}
	}
	if got := sent.with("apply_fact"); len(got) != len(paths) || got[0] != takeApplyFact {
		t.Fatalf("fact locks sent in facts = %q, want the registry's text once for each of %d paths", got, len(paths))
	}
}
