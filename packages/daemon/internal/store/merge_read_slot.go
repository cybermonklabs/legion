package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
)

// mergeReadLock is the statement of the merge read slot's session advisory lock, legion.merge_read.
const mergeReadLock = "select %s(hashtext('legion.merge_read'))"

// MergeReadSlot is the one database-wide slot of the merge read: a session advisory lock named
// legion.merge_read, held on a connection of its own outside any transaction, so that at most one
// request of any project's merge read to GitHub or Dispatch stands at a time. A reader takes it
// for one request (TakeMergeReadSlot), sends the request, and gives it back (Release) before it
// applies the answer.
//
// The connection counts as one the caller holds (acquire), so the guard refuses the caller a
// second pooled connection while it holds the slot: a reader reads what it needs before it takes
// the slot, and writes the answer after it gave the slot back.
type MergeReadSlot struct {
	conn    *pgxpool.Conn
	release func()
}

// TakeMergeReadSlot takes the merge read's slot where no other holder has it
// (pg_try_advisory_lock), and answers false, holding nothing, where one does: it never waits, so
// a busy slot spends no request and no lease time of the caller's.
func (p *Pool) TakeMergeReadSlot(ctx context.Context) (*MergeReadSlot, bool, error) {
	conn, release, err := p.acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	var taken bool
	if err := conn.QueryRow(ctx, fmt.Sprintf(mergeReadLock, "pg_try_advisory_lock")).Scan(&taken); err != nil {
		slot := &MergeReadSlot{conn: conn, release: release}
		slot.close(ctx)
		return nil, false, fmt.Errorf("take the merge read's slot: %w", err)
	}
	if !taken {
		conn.Release()
		release()
		return nil, false, nil
	}
	return &MergeReadSlot{conn: conn, release: release}, true, nil
}

// Release gives the slot back once the request it held has ended, and runs once: a second call
// does nothing, so a backstop defer cannot panic on a connection pgx has already released. A
// holder whose ctx ended — a cancelled turn, a stopping daemon — closes the slot's connection,
// which ends its session and the lock with it, as an unlock that could not run would leave the
// lock held. A connection the server closed while the slot stood means its lock ended before the
// request did, so Release logs a WARN and closes the connection. Otherwise it unlocks and returns
// the connection to the pool, and closes it where the unlock fails.
func (s *MergeReadSlot) Release(ctx context.Context) {
	if s.conn == nil {
		return
	}
	if ctx.Err() != nil {
		s.close(ctx)
		return
	}
	if s.conn.Conn().IsClosed() {
		slog.Warn("store: the merge read's slot's lock ended before its request did, so another holder may have taken the slot while the request still stood, and its connection is closed")
		s.close(ctx)
		return
	}
	var unlocked bool
	if err := s.conn.QueryRow(ctx, fmt.Sprintf(mergeReadLock, "pg_advisory_unlock")).Scan(&unlocked); err != nil || !unlocked {
		slog.Warn("store: the merge read's slot did not unlock, so its connection is closed, which gives the lock back",
			"unlocked", unlocked, "error", err)
		s.close(ctx)
		return
	}
	s.conn.Release()
	s.release()
	s.conn = nil
}

// close closes the slot's connection, on a context ctx's end does not cancel, bounded by
// sessionResetBound, removes it from the pool — the server ends the session, and the lock with
// it — and clears conn, so a second Release does nothing.
func (s *MergeReadSlot) close(ctx context.Context) {
	closeHijacked(ctx, s.conn)
	s.release()
	s.conn = nil
}
