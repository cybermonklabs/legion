package record

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/raises"
)

// LockCatchUps takes the advisory lock of issue's catch-ups for the rest of tx, the lock a
// catch-up's claim (the carrier's claim of a raise) and the drop of issue's queued catch-ups
// (DropCatchUps) take: while tx holds it, no catch-up of issue is claimed and none is dropped by
// another transaction.
func LockCatchUps(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := pg.TakeLock(ctx, tx, pg.KeyOutboxCatchUp, issue); err != nil {
		return fmt.Errorf("lock the claims of the catch-ups of %s: %w", issue, err)
	}
	return nil
}

// DropCatchUps deletes issue's queued catch-ups, the raises of kind notice and sub-kind catch-up,
// and answers the ids it deleted, whose words leave the carrier once tx commits. It keeps a
// catch-up whose notice the core has raised, one whose telling is told already (the KeptToldSource
// mark of the raise it copies, or its own), and one that carries kept decisions while a run holds
// one of its telling's raises (itself, the raise it copies, or a copy of either): that run settles
// the decisions this one claims.
func (s *Postgres) DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error) {
	// The claims of the issue's catch-ups are serialized with this drop by an advisory lock keyed
	// by the issue, which the carrier's claim of a catch-up takes too, before it marks the raise
	// held by its run: under the lock a claim either committed first, and its run's mark is read
	// below, or it waits for this transaction and claims nothing when the delete took its raise.
	//
	// The lock takes no row: a lane finishing a catch-up deletes its raise and then waits on the
	// decisions it claimed, which the callers of this drop have locked first (workflow.Adopt locks
	// them through UnclaimedKept before it queues a catch-up), so a row lock here would close a
	// deadlock (TestDroppingCatchUpsWaitsOnNoRowAFinishIsDeleting).
	if err := LockCatchUps(ctx, tx, issue); err != nil {
		return nil, err
	}
	if err := lockNoticeDrops(ctx, tx, issue, nil); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select id, coalesce((refs->>'resend_of')::bigint, id),
			coalesce((refs->'catch_up'->>'kept')::boolean, false)
		from message_raises where kind = $1 and issue = $2 and sub_kind = 'catch-up' and `+notRaisedNotice("message_raises")+`
		and not exists (select 1 from processed_events where source = $3
			and event_id = $4 || coalesce((message_raises.refs->>'resend_of')::bigint, message_raises.id))`,
		string(OutboxKindNotice), issue, KeptToldSource, outboxKeyPrefix)
	if err != nil {
		return nil, fmt.Errorf("read the queued catch-ups of %s: %w", issue, err)
	}
	type catchUp struct {
		id, telling int64
		kept        bool
	}
	queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (catchUp, error) {
		var c catchUp
		return c, row.Scan(&c.id, &c.telling, &c.kept)
	})
	if err != nil {
		return nil, fmt.Errorf("read the queued catch-ups of %s: %w", issue, err)
	}
	running, err := runningTellings(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	var drop []int64
	for _, c := range queued {
		if c.kept && running[c.telling] {
			continue
		}
		drop = append(drop, c.id)
	}
	if len(drop) == 0 {
		return nil, nil
	}
	deleted, err := tx.Query(ctx, `delete from message_raises where id = any($1) returning id`, drop)
	if err != nil {
		return nil, fmt.Errorf("drop the queued catch-ups of %s: %w", issue, err)
	}
	ids, err := pgx.CollectRows(deleted, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the dropped catch-ups of %s: %w", issue, err)
	}
	raises.ForgetOnCommit(ctx, tx, ids...)
	return ids, nil
}

// runningTellings is each telling (the raise a notice copies, or the notice's own) of issue's
// notices that a run of the carrier holds now.
func runningTellings(ctx context.Context, tx pgx.Tx, issue string) (map[int64]bool, error) {
	rows, err := tx.Query(ctx, `select id, coalesce((refs->>'resend_of')::bigint, id) from message_raises
		where kind = $1 and issue = $2`, string(OutboxKindNotice), issue)
	if err != nil {
		return nil, fmt.Errorf("read the notices of %s a run holds: %w", issue, err)
	}
	defer rows.Close()
	running := map[int64]bool{}
	for rows.Next() {
		var id, telling int64
		if err := rows.Scan(&id, &telling); err != nil {
			return nil, fmt.Errorf("read the notices of %s a run holds: %w", issue, err)
		}
		if entry, ok := raises.Held(tx, id); ok && entry.Running {
			running[telling] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the notices of %s a run holds: %w", issue, err)
	}
	return running, nil
}

// CatchUpLetOut is how the wake pacing let a held catch-up out, which its let-out writes on the
// notice for the line its wake writes (ReleaseHeldCatchUp): the moment and the turns it waited
// (Notice.PacedAt, PacedTurns), and for a row that waited in the queue, the due time its join was
// given, the wakes that passed it and that left ahead of it, and how late its turn came
// (Notice.PacedDue, PacedPassedBy, PacedLeftAhead, PacedLate).
type CatchUpLetOut struct {
	At                  time.Time
	Turns               int
	Due                 time.Time
	PassedBy, LeftAhead int
	Late                time.Duration
}

// ReleaseHeldCatchUp makes the held catch-up raise id due at out.At, the moment the wake pacing let
// its place out, and records that let-out on the notice for the line its wake writes: PacedAt
// becomes out.At, and PacedTurns out.Turns, the turns it waited (Notice.PacedAt). PacedAt is the
// real let-out moment for a raise let out at its join too: such a raise waited no turn (turns 0),
// and its line reads no wait from PacedTurns (the daemon's wakeRan), so the time from the engine's
// write to the join, which is the fact's commit, is neither a wait nor, from the let-out to the
// publish, a turn's lateness. The account of a wait — the due time, the passes, the leaves and the
// turn's lateness — is written only where it holds something, so a raise let out at its join
// carries none of those keys (Notice.PacedDue). Both are the carrier's, which holds the raise's
// words and when it is due, and change once tx commits. It answers whether the raise was held. A
// raise a newer catch-up dropped, or one let out already, is left as it is, so a let-out made
// twice, or made after the drop, changes nothing.
func ReleaseHeldCatchUp(ctx context.Context, tx pgx.Tx, id int64, out CatchUpLetOut) (bool, error) {
	held, err := CatchUpHeld(ctx, tx, id)
	if err != nil || !held {
		return false, err
	}
	at := out.At.UTC()
	raises.AmendOnCommit(ctx, tx, id, func(e *raises.Entry) {
		if !e.NextAt.Equal(CatchUpHeldAt) || e.Payload == nil {
			return
		}
		var notice Notice
		if err := json.Unmarshal(e.Payload, &notice); err != nil {
			return
		}
		notice.PacedAt, notice.PacedTurns = at, out.Turns
		notice.PacedDue, notice.PacedPassedBy, notice.PacedLeftAhead, notice.PacedLate = out.Due.UTC(), out.PassedBy, out.LeftAhead, out.Late
		if out.Due.IsZero() {
			notice.PacedDue = time.Time{}
		}
		if words, err := json.Marshal(notice); err == nil {
			e.Payload = words
		}
		e.NextAt = at
	})
	return true, nil
}

// CatchUpHeld is whether the catch-up raise id still stands held, with no due moment
// (CatchUpHeldAt): false for a raise a newer catch-up dropped and for one the wake pacing has let
// out. The daemon reads it before it gives a held raise a place in the pacing's queue, so a raise
// that is gone takes none.
func CatchUpHeld(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	var standing bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from message_raises where id = $1
		and kind = 'notice' and sub_kind = 'catch-up')`, id).Scan(&standing); err != nil {
		return false, fmt.Errorf("read whether catch-up raise %d is still held: %w", id, err)
	}
	if !standing {
		return false, nil
	}
	entry, ok := raises.Held(tx, id)
	return ok && entry.NextAt.Equal(CatchUpHeldAt), nil
}
