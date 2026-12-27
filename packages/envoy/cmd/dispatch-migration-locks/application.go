package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type target struct {
	migration pgmigrate.Migration
	set       fs.FS
	before    []pgmigrate.Migration
	through   []pgmigrate.Migration
}

type attempt struct {
	sql       string
	onSend    func()
	mu        sync.Mutex
	latest    map[*pgx.Conn]activity
	conn      *pgx.Conn
	ending    string
	pid       uint32
	began     time.Time
	started   time.Time
	answered  time.Time
	ended     time.Time
	err       error
	committed bool
	refusal   *lockRefusal

	sent, replied, over, refused chan struct{}
}

type activity struct {
	began, sent time.Time
}

type lockRefusal struct {
	pid                   uint32
	began, sent, answered time.Time
	err                   error
}

func newAttempt(sql string, onSend func()) *attempt {
	return &attempt{sql: sql, onSend: onSend, latest: map[*pgx.Conn]activity{},
		sent: make(chan struct{}), replied: make(chan struct{}), over: make(chan struct{}), refused: make(chan struct{})}
}

func (a *attempt) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	a.mu.Lock()
	latest := a.latest[conn]
	latest.sent = time.Now()
	if data.SQL == "begin" {
		latest.began = latest.sent
	}
	a.latest[conn] = latest
	fireSend := false
	switch {
	case a.conn == nil && data.SQL == a.sql:
		a.conn, a.pid, a.began, a.started = conn, conn.PgConn().PID(), latest.began, latest.sent
		close(a.sent)
		fireSend = a.onSend != nil
	case a.conn == nil && a.onSend != nil && strings.Contains(strings.ToLower(data.SQL), " nowait"):
		fireSend = true
	case conn == a.conn && !a.answered.IsZero() && a.ended.IsZero() && (data.SQL == "commit" || data.SQL == "rollback"):
		a.ending = data.SQL
	}
	onSend := a.onSend
	a.mu.Unlock()
	if fireSend {
		onSend()
	}
	return ctx
}

func (a *attempt) TraceQueryEnd(_ context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.refusal == nil && (a.conn == nil || conn == a.conn) && sqlState(data.Err) == lockNotAvailable {
		latest := a.latest[conn]
		a.refusal = &lockRefusal{pid: conn.PgConn().PID(), began: latest.began, sent: latest.sent, answered: time.Now(), err: data.Err}
		close(a.refused)
	}
	switch {
	case conn != a.conn || !a.ended.IsZero():
	case a.answered.IsZero():
		a.answered, a.err = time.Now(), data.Err
		close(a.replied)
	case a.ending != "":
		a.ended = time.Now()
		a.committed = a.ending == "commit" && data.Err == nil && data.CommandTag.String() == "COMMIT"
		close(a.over)
	}
}

type application struct {
	attempt     *attempt
	observation migrationObservation
	observing   time.Duration
	concurrent  bool
	err         error

	cancel context.CancelFunc
	done   chan struct{}
}

type inspection struct {
	transaction func(context.Context, pgx.Tx) error
	concurrent  func(context.Context, *pgx.Conn) error
	onSend      func()
}

func apply(ctx context.Context, c *cluster, t target, inspect inspection) (*application, error) {
	a := &application{attempt: newAttempt(t.migration.SQL, inspect.onSend), done: make(chan struct{})}
	db, err := openStore(ctx, c, a.attempt)
	if err != nil {
		return nil, err
	}
	if t.migration.NonTransactional {
		db.SetAfterNonTransactionalStatementForTest(func(ctx context.Context, conn *pgx.Conn) error {
			if status := conn.PgConn().TxStatus(); status != 'I' {
				return fmt.Errorf("the concurrent operation of %s returned inside a transaction (%q)", t.migration.Name, status)
			}
			a.concurrent = true
			if inspect.concurrent == nil {
				return nil
			}
			return inspect.concurrent(ctx, conn)
		})
	} else {
		db.SetMigrationStatementObserverForTest(func(ctx context.Context, tx pgx.Tx, m pgmigrate.Migration) error {
			timeout, err := readMigrationTimeout(ctx, tx, m)
			a.observation.Timeout = timeout
			return err
		})
		db.SetMigrationRecordObserverForTest(func(ctx context.Context, tx pgx.Tx, m pgmigrate.Migration) error {
			transaction, err := captureMigrationTransaction(ctx, tx, m)
			a.observation.Transaction = transaction
			if err != nil || inspect.transaction == nil {
				return err
			}
			began := time.Now()
			err = inspect.transaction(ctx, tx)
			a.observing = time.Since(began)
			return err
		})
	}
	running, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	go func() {
		defer close(a.done)
		defer db.Pool.Close()
		a.err = db.MigrateSet(running, t.set)
	}()
	return a, nil
}

func (a *application) finish() error {
	<-a.done
	a.cancel()
	return a.err
}

func (a *application) abandon() {
	a.cancel()
	<-a.done
}

func (a *application) complete(t target) error {
	if t.migration.NonTransactional {
		if !a.concurrent || a.attempt.answered.IsZero() {
			return fmt.Errorf("migration %s observation incomplete: its concurrent operation was not seen to run and return", t.migration.Name)
		}
		return nil
	}
	if err := a.observation.complete(t.migration); err != nil {
		return err
	}
	if !a.attempt.committed || a.attempt.pid != a.observation.Transaction.PID {
		return fmt.Errorf("migration %s observation incomplete: the end of its first attempt's transaction was not seen on backend %d", t.migration.Name, a.observation.Transaction.PID)
	}
	return nil
}

func openStore(ctx context.Context, c *cluster, watch *attempt) (*store.Store, error) {
	db, err := store.Open(ctx, c.url(applyingRole, applicationDatabase), store.WithPoolBudget(store.MinBudget()))
	if err != nil || watch == nil {
		return db, err
	}
	config := db.Pool.Config()
	db.Pool.Close()
	tracers := []pgx.QueryTracer{watch}
	if installed := config.ConnConfig.Tracer; installed != nil {
		tracers = []pgx.QueryTracer{installed, watch}
	}
	config.ConnConfig.Tracer = multitracer.New(tracers...)
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("open the store's pool with the checker's tracer: %w", err)
	}
	return &store.Store{Pool: store.NewPool(pool)}, nil
}

func applySetup(ctx context.Context, c *cluster, set fs.FS, migrations []pgmigrate.Migration) error {
	db, err := openStore(ctx, c, nil)
	if err != nil {
		return err
	}
	err = db.MigrateSet(ctx, set)
	db.Pool.Close()
	return errors.Join(err, verifyRecorded(ctx, c.admin, migrations))
}
