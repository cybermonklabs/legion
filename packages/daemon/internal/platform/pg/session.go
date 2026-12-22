package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/lockobserve"
)

// sessionEndBound bounds each step that ends a session's hold on its pooled connection: the unlock
// of a session lock, the reset of a migration's session, and the close of a connection whose unlock
// or reset failed. Each step is one or two round trips to a server that has just answered, so the
// bound stops only a wait for a server that no longer answers, and a longer bound would only hold
// the caller.
const sessionEndBound = 5 * time.Second

// Session is one pooled connection that its caller holds across statements, until Release or
// Close: the merge-read slot, whose session lock must stay on one connection, and the migrator,
// whose session it resets before the connection goes back. It counts in use in the class of the
// context it was taken on (ClassOf) from the hand-out until Release or Close, and the guard refuses
// its caller a second pooled connection for as long. Its caller serializes its calls.
type Session struct {
	pool    *Pool
	conn    *pgxpool.Conn
	handout *handout
	once    sync.Once
	// held is each session lock TryLock took and Unlock has not freed, which Release frees.
	held []sessionHold
	// reset is whether Migrate ran on the connection, so its session must be reset before the
	// connection goes back to the pool.
	reset bool
	// ended is whether Release or Close has run: the connection is no longer the session's to use.
	ended bool
}

type sessionHold struct {
	key     Key
	started time.Time
}

// Session takes a pooled connection in the class ctx names, through the pool's one hand-out.
func (p *Pool) Session(ctx context.Context) (*Session, error) {
	conn, handed, err := p.acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &Session{pool: p, conn: conn, handout: handed}, nil
}

// TryLock takes a session lock of the registry, one that takes no arguments, on the session's
// connection, and never waits.
func (s *Session) TryLock(ctx context.Context, key Key) (bool, error) {
	taken, err := TryLock(ctx, s.conn, key)
	started := s.pool.ObserveTryLock(key, taken, err)
	if err == nil && taken {
		s.held = append(s.held, sessionHold{key: key, started: started})
	}
	return taken, err
}

// Unlock frees a session lock TryLock took on the session's connection.
func (s *Session) Unlock(ctx context.Context, key Key) (bool, error) {
	unlocked, err := Unlock(ctx, s.conn, key)
	if err == nil && unlocked {
		if i := slices.IndexFunc(s.held, func(held sessionHold) bool { return held.key == key }); i >= 0 {
			s.pool.EndSessionHold(key, s.held[i].started)
			s.held = slices.Delete(s.held, i, i+1)
		}
	}
	return unlocked, err
}

// Transact runs write in one transaction on the session's connection through the pool's own
// commit machinery (TransactRaw), so write's hooks and bounds are those of every other transaction.
// Its statements pass the argument rule, and it counts in the session's class. It begins as every
// write of the pool begins (beginOn), so on a gated pool it holds the leader gate.
func (s *Session) Transact(ctx context.Context, write func(ctx context.Context, tx pgx.Tx) error) error {
	return TransactRaw(ctx, &sessionBegin{session: s}, pgx.TxOptions{}, write)
}

// ErrSessionEnded is a session's Transact after its Release or Close: the connection is no longer
// the session's, and a transaction on another one would not hold the session's lock.
var ErrSessionEnded = errors.New("platform/pg: the session has ended")

// sessionBegin begins the session's transaction on the session's connection, once, and refuses
// where the session has already ended (ErrSessionEnded). Every later begin through it is an
// outcome read of a commit whose reply was lost (readOutcome, and the watcher's pollOutcome, which
// runs after Transact returns and so after the caller may have given the session's connection
// back), so it takes a connection of the pool's and never reads the session's. The first begin runs
// on the session's caller, which serializes it with Release and Close; a later one may run on the
// watcher, which reads only begun, set before the watcher starts.
type sessionBegin struct {
	session *Session
	begun   bool
}

func (b *sessionBegin) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	if b.begun {
		return b.session.pool.BeginRaw(ctx, options)
	}
	b.begun = true
	if b.session.ended {
		return nil, ErrSessionEnded
	}
	first, err := b.session.pool.admitBegin(ctx, options)
	if err != nil {
		return nil, err
	}
	tx, err := b.session.pool.beginOn(ctx, b.session.conn, options, first)
	if err != nil {
		return nil, err
	}
	// No conn: the transaction's end gives nothing back, since the session holds the connection.
	tx.handout = b.session.handout
	return tx, nil
}

// MigrationTx is the transaction of one migration (Session.Migrate). Its statements are a
// migration's own text and the schema_version reads and writes around it, and they pass the
// argument rule.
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

// Migrate runs fn in one transaction on the session's connection, after it takes the migration
// lock (KeyMigrate), which the transaction holds to its end. The session is then reset before its
// connection goes back (Release): a migration's own text can run a SET without LOCAL, and its
// stored code can call set_config(..., false), and either stays on the session after the commit.
func (s *Session) Migrate(ctx context.Context, fn func(ctx context.Context, tx *MigrationTx) error) error {
	s.reset = true
	locks := lockobserve.NewScope(s.pool.lockObserver)
	ctx = lockobserve.WithScope(ctx, locks)
	defer locks.EndFrom(0)
	return pgx.BeginFunc(ctx, s.conn, func(tx pgx.Tx) error {
		if err := TakeLock(ctx, tx, KeyMigrate); err != nil {
			return fmt.Errorf("lock the schema: %w", err)
		}
		return fn(ctx, &MigrationTx{tx: tx})
	})
}

// Release gives the connection back, once: it frees each session lock the session still holds,
// resets a migration's session, then returns the connection to the pool. A connection pgx has
// already closed returns to the pool, which destroys it. One whose unlock or reset failed carries a
// session nobody knows, so Release removes it from the pool and closes it (Close), which ends its
// session and every lock it held, and logs the failure at WARN.
func (s *Session) Release(ctx context.Context) {
	s.release(ctx, "")
}

// release is Release, with the name of the migration that ran on the session for its log.
func (s *Session) release(ctx context.Context, migration string) {
	s.once.Do(func() {
		s.ended = true
		defer s.handout.release()
		defer s.endObservedHolds()
		if s.conn.Conn().IsClosed() {
			s.conn.Release()
			return
		}
		ending, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionEndBound)
		defer cancel()
		if err := s.end(ending); err != nil {
			s.pool.logger().Warn("legion: a session's connection could not be given back clean, so it is closed and not returned to the pool",
				"migration", migration, "error", err)
			s.close(ctx)
			return
		}
		s.conn.Release()
	})
}

// end frees the session's locks and resets a migration's session.
//
// The reset runs DISCARD ALL and then pgx's DeallocateAll. DISCARD ALL gives each setting its reset
// value, ends a SET ROLE, and drops temporary tables and the server's prepared statements. pgx
// caches prepared statements on each connection, and after DISCARD ALL it would still name
// statements the server dropped, so the next cached query would fail with SQLSTATE 26000;
// DeallocateAll empties those caches. The reset keeps the idle bound: Open gives it to each
// connection as a startup parameter, and DISCARD ALL gives such a setting its startup value, not
// the server's default.
func (s *Session) end(ctx context.Context) error {
	for i, held := range s.held {
		unlocked, err := Unlock(ctx, s.conn, held.key)
		if err != nil {
			return err
		}
		if !unlocked {
			return errors.New("platform/pg: a session lock the session held was no longer held")
		}
		s.pool.EndSessionHold(held.key, held.started)
		s.held[i].started = time.Time{}
	}
	s.held = nil
	if !s.reset {
		return nil
	}
	if _, err := s.conn.Exec(ctx, "discard all"); err != nil {
		return err
	}
	return s.conn.Conn().DeallocateAll(ctx)
}

// Close removes the connection from the pool and closes it, once, which ends its session and every
// lock it held.
func (s *Session) Close(ctx context.Context) {
	s.once.Do(func() {
		s.ended = true
		defer s.handout.release()
		defer s.endObservedHolds()
		s.close(ctx)
	})
}

// close closes the connection on a context ctx's end does not cancel, bounded by sessionEndBound,
// so the Terminate is sent even for a caller that stopped.
func (s *Session) close(ctx context.Context) {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionEndBound)
	defer cancel()
	_ = s.conn.Hijack().Close(closing)
}

func (s *Session) endObservedHolds() {
	for _, held := range s.held {
		s.pool.EndSessionHold(held.key, held.started)
	}
	s.held = nil
}
