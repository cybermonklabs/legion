//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/poolguard"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/ownerrule"
)

type transactionViewerTestKey struct{}

type wrappingTx struct{ pgx.Tx }

func (w wrappingTx) Unwrapped() pgx.Tx { return w.Tx }

func TestTransactionViewerReplacesSettingsAndKeepsSnapshotContext(t *testing.T) {
	t.Parallel()
	background := context.Background()
	_, request := openRequestProbe(t)
	var ordinary, snapshots atomic.Int64
	ctx := context.WithValue(background, transactionViewerTestKey{}, "caller")
	ctx = WithViewerSource(ctx, func(context.Context) (*PreparedViewer, error) {
		ordinary.Add(1)
		return Prepare(Viewer{Sees: []string{"PUB", "PRIV"}, Open: true})
	})
	ctx = WithOwnerRules(ctx, "GET /boundary", []ownerrule.Rule{OwnerReadsAccess})
	ctx = WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		if options.IsoLevel != pgx.RepeatableRead || options.AccessMode != pgx.ReadOnly {
			return nil, nil, fmt.Errorf("wrong options: %+v", options)
		}
		if ctx.Value(transactionViewerTestKey{}) != "caller" {
			return nil, nil, errors.New("lost caller context")
		}
		var all []int
		if err := AsOwnerIn(ctx, tx, OwnerReadsAccess, func(q Queryer) error { return q.QueryRow(ctx, probeRows).Scan(&all) }); err != nil {
			return nil, nil, err
		}
		if !slices.Equal(all, []int{1, 2, 3}) {
			return nil, nil, fmt.Errorf("grant read saw %v", all)
		}
		prepared, err := Prepare(Viewer{Sees: []string{"PUB"}, Person: "fresh@example.com", Session: "fresh-session", HeldTo: "PUB"})
		return context.WithValue(ctx, transactionViewerTestKey{}, snapshots.Add(1)), prepared, err
	})
	ctx = poolguard.WithTransactionTracking(ctx)
	tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(background) }()
	if ordinary.Load() != 0 || snapshots.Load() != 1 {
		t.Fatalf("ordinary=%d snapshots=%d", ordinary.Load(), snapshots.Load())
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
		t.Fatalf("fresh read=%v", got)
	}
	var role, person, session, project string
	var sees []string
	var open bool
	if err := tx.QueryRow(ctx, `select current_user::text, dispatch_viewer_projects(), dispatch_viewer_person(), dispatch_viewer_session(), dispatch_viewer_project(), dispatch_viewer_open()`).Scan(&role, &sees, &person, &session, &project, &open); err != nil || role != RequestRole || !slices.Equal(sees, []string{"PUB"}) || person != "fresh@example.com" || session != "fresh-session" || project != "PUB" || open {
		t.Fatalf("settings role=%s sees=%v person=%s session=%s project=%s open=%t: %v", role, sees, person, session, project, open, err)
	}
	if got := TransactionContext(tx); got == nil || got.Value(transactionViewerTestKey{}) != int64(1) {
		t.Fatalf("transaction context=%v", got)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for name, carrier := range map[string]pgx.Tx{"savepoint": savepoint, "wrapped twice": wrappingTx{wrappingTx{tx}}} {
		if got := TransactionContext(carrier); got == nil || got.Value(transactionViewerTestKey{}) != int64(1) {
			t.Fatalf("%s: context=%v", name, got)
		}
	}
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := SetViewer(ctx, tx, Viewer{Sees: []string{"PRIV"}}); err != nil {
		t.Fatal(err)
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{2}) {
		t.Fatal(got)
	}
	var cleared bool
	if err := tx.QueryRow(ctx, `select current_user = 'dispatch_app' and dispatch_viewer_person() is null and dispatch_viewer_session() is null and dispatch_viewer_project() is null and not dispatch_viewer_open()`).Scan(&cleared); err != nil || !cleared {
		t.Fatalf("SetViewer failed to replace every setting or changed role: %t %v", cleared, err)
	}
}

func TestTransactionViewerFailureRollsBackBeforeReturning(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	for _, row := range []struct {
		name    string
		resolve TransactionViewerSource
	}{
		{"source error", func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			_, err := tx.Exec(ctx, `insert into rls_probe values (99, 'PUB')`)
			if err != nil {
				return nil, nil, err
			}
			return nil, nil, errors.New("grant failed")
		}},
		{"nil viewer", func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			return ctx, nil, nil
		}},
		{"settings error", func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			_, _ = tx.Exec(ctx, `select 1/0`)
			prepared, err := Prepare(Viewer{})
			return ctx, prepared, err
		}},
		{"cancelled source", func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			prepared, err := Prepare(Viewer{})
			return cancelled, prepared, err
		}},
	} {
		for begun, begin := range map[string]func(context.Context) (pgx.Tx, error){
			"": request.Begin,
			" within a bound": func(ctx context.Context) (pgx.Tx, error) {
				return request.BeginTx(WithAcquireBound(ctx, background), pgx.TxOptions{})
			},
		} {
			t.Run(row.name+begun, func(t *testing.T) {
				viewed := WithViewer(background, Viewer{Sees: []string{"PUB"}})
				readProbe(t, viewed, request)
				ctx := poolguard.WithTransactionTracking(WithTransactionViewerSource(viewed, row.resolve))
				if tx, err := begin(ctx); err == nil || errors.Is(err, ErrAcquireWait) || tx != nil {
					if tx != nil {
						_ = tx.Rollback(background)
					}
					t.Fatalf("returned tx=%v err=%v", tx, err)
				}
				if held := request.Stat().AcquiredConns(); held != 0 || poolguard.HoldsPooledConnection(ctx) {
					t.Fatalf("failed boundary retained %d connections, connection mark %t", held, poolguard.HoldsPooledConnection(ctx))
				}
				if got := readProbe(t, background, system.Pool); !slices.Equal(got, []int{1, 2, 3}) {
					t.Fatalf("failed callback committed %v", got)
				}
			})
		}
	}
	ctx := WithViewerSource(background, func(context.Context) (*PreparedViewer, error) { return Prepare(Viewer{Sees: []string{"PUB"}}) })
	if tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}); !errors.Is(err, ErrNoTransactionViewer) || tx != nil {
		t.Fatalf("dynamic viewer without boundary tx=%v err=%v", tx, err)
	}
}

func TestABoundedBeginCarriesTheViewerAndReturnsItsConnection(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, _ := openRequestProbe(t)
	request, err := openRequestPool(background, system.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	viewed := WithViewer(background, Viewer{Sees: []string{"PUB"}})
	options := pgx.TxOptions{IsoLevel: pgx.ReadCommitted}
	refuse := func(what string, ctx, bound context.Context, want error) {
		t.Helper()
		tx, err := request.BeginTx(WithAcquireBound(ctx, bound), options)
		if tx != nil {
			_ = tx.Rollback(background)
		}
		if !errors.Is(err, want) || tx != nil {
			t.Errorf("a begin %s answered tx=%v err=%v, want %v", what, tx, err, want)
		}
	}
	request.pool.Reset()
	refuse("that makes its connection", viewed, background, ErrAcquireWait)
	for ended, end := range map[string]func(pgx.Tx) error{
		"a commit":   func(tx pgx.Tx) error { return tx.Commit(background) },
		"a rollback": func(tx pgx.Tx) error { return tx.Rollback(background) },
	} {
		ctx := poolguard.WithTransactionTracking(viewed)
		tx, err := request.BeginTx(WithAcquireBound(ctx, background), options)
		if err != nil {
			t.Fatalf("begin before %s: %v", ended, err)
		}
		var role string
		var ids []int
		if err := tx.QueryRow(ctx, `select current_user::text, array(select id from rls_probe order by id)`).Scan(&role, &ids); err != nil || role != RequestRole || !slices.Equal(ids, []int{1}) {
			t.Errorf("the first statement before %s ran as %s and read %v, %v; want %s and [1]", ended, role, ids, err, RequestRole)
		}
		if held := request.Stat().AcquiredConns(); held != 1 || !poolguard.HoldsPooledConnection(ctx) {
			t.Errorf("before %s the pool lent %d connections, mark %t; want 1 and true", ended, held, poolguard.HoldsPooledConnection(ctx))
		}
		if err := end(tx); err != nil {
			t.Fatalf("%s: %v", ended, err)
		}
		_ = tx.Rollback(background)
		if held := request.Stat().AcquiredConns(); held != 0 || poolguard.HoldsPooledConnection(ctx) {
			t.Fatalf("after %s the pool lent %d connections, mark %t; want 0 and false", ended, held, poolguard.HoldsPooledConnection(ctx))
		}
	}
	refuse("with no viewer", background, background, ErrNoViewer)

	holder, err := request.BeginTx(viewed, options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(background) }()
	bound, cancel := context.WithTimeout(background, time.Millisecond)
	defer cancel()
	refuse("on a full pool past its bound", viewed, bound, context.DeadlineExceeded)
	readProbe(t, background, system.Pool)
	owned, err := request.BeginTx(WithAcquireBound(WithSystemWork(background), background), options)
	if err != nil {
		t.Fatalf("the server's own begin while the request pool is full: %v", err)
	}
	defer func() { _ = owned.Rollback(background) }()
	if got := readProbe(t, background, owned); !slices.Equal(got, []int{1, 2, 3}) {
		t.Errorf("the server's own transaction read %v, want every row", got)
	}
}

func TestIndependentTransactionViewersAndImportedSnapshots(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	exporter, err := system.Pool.BeginTx(background, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exporter.Rollback(background) }()
	var snapshot string
	if err := exporter.QueryRow(background, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	ctx := WithTransactionViewerSource(WithViewer(background, Viewer{Sees: []string{"PUB", "PRIV"}}), func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		call := calls.Add(1)
		project := "PUB"
		if call == 2 {
			project = "PRIV"
		}
		prepared, err := Prepare(Viewer{Sees: []string{project}})
		return context.WithValue(ctx, transactionViewerTestKey{}, call), prepared, err
	})
	first, err := request.ImportSnapshot(ctx, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(background) }()
	second, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(background) }()
	if got := readProbe(t, ctx, first); !slices.Equal(got, []int{1}) {
		t.Fatal(got)
	}
	if got := readProbe(t, ctx, second); !slices.Equal(got, []int{2}) {
		t.Fatal(got)
	}
	if TransactionContext(first).Value(transactionViewerTestKey{}) != int64(1) || TransactionContext(second).Value(transactionViewerTestKey{}) != int64(2) || calls.Load() != 2 {
		t.Fatal("independent viewer state was shared")
	}
}

// TestAnImporterTakesTheViewerOfItsExporter: a transaction that imports a snapshot runs under the viewer that the
// exporter resolved. A resolve of its own answers the same viewer, also where access ended between the two, and the
// next transaction sees that end.
func TestAnImporterTakesTheViewerOfItsExporter(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	exec := func(statement string) {
		t.Helper()
		if _, err := system.Pool.Exec(background, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`create table probe_grants (project_key text)`)
	exec(`insert into probe_grants values ('PRIV')`)
	var resolves atomic.Int64
	ctx := WithViewerSource(background, func(context.Context) (*PreparedViewer, error) {
		return nil, errors.New("a snapshot asked for the viewer of ordinary statements")
	})
	ctx = WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		resolves.Add(1)
		var granted []string
		if err := AsOwnerIn(ctx, tx, OwnerReadsAccess, func(q Queryer) error {
			return q.QueryRow(ctx, `select coalesce(array_agg(project_key), '{}') from probe_grants`).Scan(&granted)
		}); err != nil {
			return nil, nil, err
		}
		prepared, err := Prepare(Viewer{Sees: granted})
		return ctx, prepared, err
	})
	options := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
	exporter, err := request.BeginTx(ctx, options)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exporter.Rollback(background) }()
	var snapshot string
	if err := exporter.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	exec(`delete from probe_grants`)

	importing := func(ctx context.Context) (pgx.Tx, error) { return request.ImportSnapshot(ctx, snapshot) }
	beginning := func(ctx context.Context) (pgx.Tx, error) { return request.BeginTx(ctx, options) }
	read := func(ctx context.Context, begin func(context.Context) (pgx.Tx, error)) []int {
		t.Helper()
		tx, err := begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(background) }()
		return readProbe(t, ctx, tx)
	}
	if got := read(WithViewerOf(ctx, exporter), importing); !slices.Equal(got, []int{2}) || resolves.Load() != 1 {
		t.Fatalf("the importer read %v after %d resolves, want the exporter's row 2 and its one resolve", got, resolves.Load())
	}
	if got := read(ctx, importing); !slices.Equal(got, []int{2}) || resolves.Load() != 2 {
		t.Fatalf("an importer that resolves for itself read %v after %d resolves, want row 2 after 2", got, resolves.Load())
	}
	if got := read(ctx, beginning); len(got) != 0 || resolves.Load() != 3 {
		t.Fatalf("the transaction after the access ended read %v after %d resolves, want no row after 3", got, resolves.Load())
	}
}

func TestTransactionViewerRestartsOutsideTheConnectionAndKeepsOneGateDeadline(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	var snapshots, workCalls int
	var deadline time.Time
	ctx := poolguard.WithTransactionTracking(WithViewer(background, Viewer{Sees: []string{"PUB"}}))
	ctx = WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		snapshots++
		work := TransactionViewerWorkContext(ctx)
		if snapshots == 2 || snapshots == 3 {
			got, ok := work.Deadline()
			if !ok || !got.Equal(deadline) {
				return ctx, nil, fmt.Errorf("retry %d changed gate deadline from %s to %s", snapshots, deadline, got)
			}
		}
		var count int
		if err := AsOwnerIn(work, tx, OwnerReadsAccess, func(q Queryer) error {
			return q.QueryRow(work, `select count(*) from rls_probe`).Scan(&count)
		}); err != nil {
			return ctx, nil, err
		}
		if count != 3+min(workCalls, 1) {
			return ctx, nil, fmt.Errorf("snapshot %d read %d rows after %d outside writes", snapshots, count, workCalls)
		}
		if snapshots <= 2 {
			return ctx, nil, &TransactionViewerRestartError{
				Deadline: time.Now().Add(time.Minute), Expired: errors.New("the test gate ended"),
				AfterRollback: func(work context.Context) error {
					if poolguard.HoldsPooledConnection(ctx) {
						return errors.New("the restart work still holds the failed transaction's connection")
					}
					got, ok := work.Deadline()
					if !ok {
						return errors.New("the restart work has no deadline")
					}
					if workCalls == 0 {
						deadline = got
						if _, err := system.Pool.Exec(work, `insert into rls_probe values (4, 'PUB')`); err != nil {
							return err
						}
					} else if !got.Equal(deadline) {
						return errors.New("a new restart reset the deadline")
					}
					workCalls++
					return nil
				},
			}
		}
		prepared, err := Prepare(Viewer{Sees: []string{"PUB"}})
		return context.WithValue(ctx, transactionViewerTestKey{}, "fresh"), prepared, err
	})
	tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(background)
	boundary := TransactionContext(tx)
	if snapshots != 3 || workCalls != 2 || boundary == nil || boundary.Err() != nil ||
		boundary.Value(transactionViewerTestKey{}) != "fresh" {
		t.Fatalf("snapshots=%d work=%d boundary=%v, want three, two and a live fresh context", snapshots, workCalls, boundary)
	}
	if rows := readProbe(t, ctx, tx); !slices.Equal(rows, []int{1, 4}) {
		t.Fatalf("the restarted snapshot reads %v, want [1 4]", rows)
	}
	if err := tx.Rollback(background); err != nil {
		t.Fatal(err)
	}
	next, err := request.BeginTx(boundary, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("a later snapshot inherited the cancelled admission bound: %v", err)
	}
	defer next.Rollback(background)
}

func TestTransactionViewerRefusesToRestartAnImportedSnapshot(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	exporter, err := system.Pool.BeginTx(background, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer exporter.Rollback(background)
	var snapshot string
	if err := exporter.QueryRow(background, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	restart := &TransactionViewerRestartError{
		Deadline: time.Now().Add(time.Minute), Expired: errors.New("the test gate ended"),
		AfterRollback: func(context.Context) error {
			t.Error("an importer ran work for a replacement snapshot")
			return nil
		},
	}
	ctx := WithTransactionViewerSource(WithViewer(background, Viewer{Sees: []string{"PUB"}}),
		func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			return ctx, nil, restart
		})
	tx, err := request.ImportSnapshot(ctx, snapshot)
	if tx != nil || !errors.Is(err, restart) {
		if tx != nil {
			_ = tx.Rollback(background)
		}
		t.Fatalf("the importer answered transaction=%v error=%v, want no transaction and its restart refusal", tx, err)
	}
}
