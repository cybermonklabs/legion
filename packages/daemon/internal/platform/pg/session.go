package pg

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Session holds a pooled connection until Release or Close. The caller serializes its operations.
type Session struct {
	pool    *Pool
	conn    *pgxpool.Conn
	release func()
	once    sync.Once
	held    bool
	reset   bool
}

// Session acquires a pooled connection in the class named by ctx.
func (p *Pool) Session(ctx context.Context) (*Session, error) {
	conn, release, err := p.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &Session{pool: p, conn: conn, release: release}, nil
}

// TryLock takes a registered session lock on the held connection.
func (s *Session) TryLock(ctx context.Context, key Key, params ...any) (bool, error) {
	taken, err := TryLock(ctx, s.conn, key, params...)
	if err == nil && taken {
		s.held = true
	}
	return taken, err
}

// Unlock releases a registered session lock on the held connection.
func (s *Session) Unlock(ctx context.Context, key Key, params ...any) (bool, error) {
	unlocked, err := Unlock(ctx, s.conn, key, params...)
	if err == nil && unlocked {
		s.held = false
	}
	return unlocked, err
}

// Transact runs write on the session's connection through the shared commit machinery.
func (s *Session) Transact(ctx context.Context, write func(context.Context, pgx.Tx) error) error {
	return TransactRaw(ctx, sessionBegin{s}, pgx.TxOptions{}, write)
}

type sessionBegin struct{ session *Session }

func (b sessionBegin) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	// Outcome reads use a fresh connection when a lost commit closed the session.
	if b.session.conn.Conn().IsClosed() {
		return b.session.pool.BeginRaw(ctx, opts)
	}
	tx, err := b.session.conn.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &storeTx{Tx: tx, readOnly: opts.AccessMode == pgx.ReadOnly}, nil
}

// MigrationTx sends migration text as-is under the argument rule.
type MigrationTx struct{ tx pgx.Tx }

func (t *MigrationTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return t.tx.Exec(ctx, sql, storableArgs(args)...)
}

func (t *MigrationTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return t.tx.Query(ctx, sql, storableArgs(args)...)
}

func (t *MigrationTx) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return t.tx.QueryRow(ctx, sql, storableArgs(args)...)
}

// Migrate runs one migration transaction under the registry's migration lock. Release resets
// its session before another caller receives it, including after a failed migration.
func (s *Session) Migrate(ctx context.Context, fn func(context.Context, *MigrationTx) error) error {
	s.reset = true
	return pgx.BeginFunc(ctx, s.conn, func(tx pgx.Tx) error {
		if err := TakeLock(ctx, tx, KeyMigrate); err != nil {
			return err
		}
		return fn(ctx, &MigrationTx{tx: tx})
	})
}

// Release returns the connection once, resetting a migration session and releasing a held lock.
// A connection that cannot be reset or unlocked is closed rather than returned to the pool.
func (s *Session) Release(ctx context.Context) {
	s.once.Do(func() {
		defer s.release()
		if ctx.Err() != nil || s.conn.Conn().IsClosed() {
			s.close(ctx)
			return
		}
		if s.held {
			ok, err := Unlock(ctx, s.conn, KeyMergeRead)
			if err != nil || !ok {
				s.close(ctx)
				return
			}
		}
		if s.reset {
			reset, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_, err := s.conn.Exec(reset, "discard all")
			if err == nil {
				err = s.conn.Conn().DeallocateAll(reset)
			}
			if err != nil {
				slog.Warn("legion: the session reset of a migration's connection failed, so the connection is closed and not returned to the pool", "error", err)
				s.close(ctx)
				return
			}
		}
		s.conn.Release()
	})
}

// Close removes the session from the pool and closes it once.
func (s *Session) Close(ctx context.Context) {
	s.once.Do(func() {
		defer s.release()
		s.close(ctx)
	})
}

func (s *Session) close(ctx context.Context) {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = s.conn.Hijack().Close(closing)
}
