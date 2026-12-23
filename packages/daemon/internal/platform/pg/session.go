package pg

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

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
	held    []Key
	reset   bool
	ended   bool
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
	if err == nil && taken {
		s.held = append(s.held, key)
	}
	return taken, err
}

// Unlock frees a session lock TryLock took on the session's connection.
func (s *Session) Unlock(ctx context.Context, key Key) (bool, error) {
	unlocked, err := Unlock(ctx, s.conn, key)
	if err == nil && unlocked {
		if i := slices.Index(s.held, key); i >= 0 {
			s.held = slices.Delete(s.held, i, i+1)
		}
	}
	return unlocked, err
}

// Transact runs write in one transaction on the session's connection through the pool's own
// commit machinery (TransactRaw), so write's hooks and bounds are those of every other transaction.
// Its statements pass the argument rule, and it counts in the session's class.
func (s *Session) Transact(ctx context.Context, write func(ctx context.Context, tx pgx.Tx) error) error {
	return TransactRaw(ctx, &sessionBegin{session: s}, pgx.TxOptions{}, write)
}

// ErrSessionEnded is a session's Transact after its Release or Close: the connection is no longer
// the session's, and a transaction on another one would not hold the session's lock.
var ErrSessionEnded = errors.New("platform/pg: the session has ended")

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
	tx, err := b.session.conn.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return &storeTx{Tx: tx, handout: b.session.handout, readOnly: options.AccessMode == pgx.ReadOnly}, nil
}

// Release gives the connection back, once: it frees each session lock the session still holds,
// resets a migration's session, then returns the connection to the pool. A connection pgx has
// already closed returns to the pool, which destroys it. One whose unlock or reset failed carries a
// session nobody knows, so Release removes it from the pool and closes it (Close), which ends its
// session and every lock it held, and logs the failure at WARN.
func (s *Session) Release(ctx context.Context) {
	s.release(ctx, "")
}

func (s *Session) release(ctx context.Context, migration string) {
	s.once.Do(func() {
		s.ended = true
		defer s.handout.release()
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

func (s *Session) end(ctx context.Context) error {
	for _, key := range s.held {
		unlocked, err := Unlock(ctx, s.conn, key)
		if err != nil {
			return err
		}
		if !unlocked {
			return errors.New("platform/pg: a session lock the session held was no longer held")
		}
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
		s.close(ctx)
	})
}

func (s *Session) close(ctx context.Context) {
	closing, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionEndBound)
	defer cancel()
	_ = s.conn.Hijack().Close(closing)
}
