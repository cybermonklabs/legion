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

type Session struct {
	pool    *Pool
	conn    *pgxpool.Conn
	handout *handout
	once    sync.Once
	held    []Key
	reset   bool
	ended   bool
}

func (p *Pool) Session(ctx context.Context) (*Session, error) {
	conn, handed, err := p.acquire(ctx)
	if err != nil {
		return nil, err
	}
	return &Session{pool: p, conn: conn, handout: handed}, nil
}

func (s *Session) TryLock(ctx context.Context, key Key) (bool, error) {
	taken, err := TryLock(ctx, s.conn, key)
	if err == nil && taken {
		s.held = append(s.held, key)
	}
	return taken, err
}

func (s *Session) Unlock(ctx context.Context, key Key) (bool, error) {
	unlocked, err := Unlock(ctx, s.conn, key)
	if err == nil && unlocked {
		if i := slices.Index(s.held, key); i >= 0 {
			s.held = slices.Delete(s.held, i, i+1)
		}
	}
	return unlocked, err
}

func (s *Session) Transact(ctx context.Context, write func(ctx context.Context, tx pgx.Tx) error) error {
	return TransactRaw(ctx, &sessionBegin{session: s}, pgx.TxOptions{}, write)
}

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
	first, err := b.session.pool.admitBegin(ctx, options)
	if err != nil {
		return nil, err
	}
	tx, err := b.session.pool.beginOn(ctx, b.session.conn, options, first)
	if err != nil {
		return nil, err
	}
	tx.handout = b.session.handout
	return tx, nil
}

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
