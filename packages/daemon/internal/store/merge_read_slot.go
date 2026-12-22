package store

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
)

// MergeReadSlot is the one database-wide slot of the merge read: a session advisory lock named
// legion.merge_read, held on a connection of its own outside any transaction, so that at most one
// request of any project's merge read to GitHub or Dispatch stands at a time. A reader takes it
// for one request (TakeMergeReadSlot), reserves that request's attempt on its connection
// (Transact), sends the request, and gives it back (Release) before it applies the answer.
//
// The connection counts as one the caller holds (acquire), so the guard refuses the caller a
// second pooled connection while it holds the slot: a reader reads what it needs before it takes
// the slot, and writes the answer after it gave the slot back.
type MergeReadSlot struct {
	conn    *pgxpool.Conn
	release func()
	pg      *pg.Pool
	started time.Time
}

// TakeMergeReadSlot takes the merge read's slot where no other holder has it
// (pg_try_advisory_lock), and answers false, holding nothing, where one does: it never waits, so
// a busy slot spends no request and no lease time of the caller's.
func (p *Pool) TakeMergeReadSlot(ctx context.Context) (*MergeReadSlot, bool, error) {
	conn, release, err := p.acquire(ctx)
	if err != nil {
		return nil, false, err
	}
	taken, err := pg.TryLock(ctx, conn, pg.KeyMergeRead)
	started := p.pg.ObserveTryLock(pg.KeyMergeRead, taken, err)
	if err != nil {
		slot := &MergeReadSlot{conn: conn, release: release}
		slot.close(ctx)
		return nil, false, fmt.Errorf("take the merge read's slot: %w", err)
	}
	if !taken {
		conn.Release()
		release()
		return nil, false, nil
	}
	return &MergeReadSlot{conn: conn, release: release, pg: p.pg, started: started}, true, nil
}

// Transact runs write in one transaction on the slot's connection, through the boundary's own
// begin (TransactWith), so write's hooks and bounds are those of every other transaction. It
// commits before the request it reserves is sent: the reservation of the request's attempt
// (CheckpointMergeRead), so a crash after the send cannot give a spent attempt back.
func (s *MergeReadSlot) Transact(ctx context.Context, write func(ctx context.Context, tx pgx.Tx) error) error {
	return TransactWith(ctx, s.conn, pgx.TxOptions{}, write)
}

// Release gives the slot back once the request it held has ended, and runs once: a second call
// does nothing, so a backstop defer cannot panic on a connection pgx has already released. A
// holder whose ctx ended — a cancelled turn, a stopping daemon — closes the slot's connection,
// which ends its session and the lock with it, as an unlock that could not run would leave the
// lock held. Otherwise it unlocks and returns the connection to the pool. Where the unlock fails
// — as it does where the server ended the session, which pgx learns only at this statement — it
// logs a WARN that the lock ended before the request did and another holder may have taken the
// slot, and closes the connection, which gives the lock back.
func (s *MergeReadSlot) Release(ctx context.Context) {
	if s.conn == nil {
		return
	}
	if ctx.Err() != nil {
		s.close(ctx)
		return
	}
	unlocked, err := pg.Unlock(ctx, s.conn, pg.KeyMergeRead)
	if err != nil || !unlocked {
		slog.Warn("store: the merge read's slot did not unlock, so its connection is closed, which gives the lock back; where the session had ended, the lock ended before the request did and another holder may have taken the slot",
			"unlocked", unlocked, "error", err)
		s.close(ctx)
		return
	}
	s.pg.EndSessionHold(pg.KeyMergeRead, s.started)
	s.conn.Release()
	s.release()
	s.conn = nil
}

// close closes the slot's connection, on a context ctx's end does not cancel, bounded by
// sessionResetBound, removes it from the pool — the server ends the session, and the lock with
// it — and clears conn, so a second Release does nothing.
func (s *MergeReadSlot) close(ctx context.Context) {
	closeHijacked(ctx, s.conn)
	s.pg.EndSessionHold(pg.KeyMergeRead, s.started)
	s.release()
	s.conn = nil
}

// mergeReadProgressKeys is the set of fields the executor owns in MergeReadProgress.
var mergeReadProgressKeys = []string{
	"stage", "state", "cursor", "resolved", "bases", "candidates", "attempts", "failures",
	"cause", "retryAt", "reserved", "uncertain", "metadataReads", "refreshes", "refreshesRead",
}

// CheckpointMergeRead writes progress, a merge read's saved progress (the record's
// MergeReadProgress, as JSON), over the progress of the merge_read outbox row id, only while lease
// still holds the row, and answers whether it did. It writes that one field, so who asked and what
// they asked, which a door may write over while the read runs, stay as the door left them. A door
// may also ask links refreshes meanwhile, which it counts in the stored progress (refreshes): the
// stored count stands over the one progress carries, so a refresh asked during the turn stays
// asked, while the count of refreshes the turn's links read answered (refreshesRead) is the turn's.
// A row this build cannot read (outboxread.LockReadable) is left as it is, and answers false, as
// a row the lease no longer holds does.
func CheckpointMergeRead(ctx context.Context, tx pgx.Tx, id int64, lease string, progress json.RawMessage) (bool, error) {
	const leasedMergeRead = `id = $1 and lease_token = $2 and kind = 'merge_read'`
	locked, err := outboxread.LockReadable(ctx, tx, leasedMergeRead, id, lease)
	if err != nil {
		return false, fmt.Errorf("save the progress of merge read row %d: %w", id, err)
	}
	tag, err := tx.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{progress}',
			((case when jsonb_typeof(payload->'progress') = 'object' then payload->'progress' else '{}'::jsonb end) - $4::text[])
			|| ($3::jsonb - 'refreshes') || coalesce(jsonb_strip_nulls(jsonb_build_object('refreshes', payload->'progress'->'refreshes')), '{}'::jsonb))
		where `+leasedMergeRead+` and outbox.id = any($5) and `+outboxReadable,
		id, lease, string(progress), mergeReadProgressKeys, locked.IDs)
	if err != nil {
		return false, fmt.Errorf("save the progress of merge read row %d: %w", id, err)
	}
	return tag.RowsAffected() == 1, nil
}
