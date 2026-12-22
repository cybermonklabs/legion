package record

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
)

// LockCatchUps takes the advisory lock of issue's catch-ups for the rest of tx, the lock a
// catch-up's claim (ClaimRow) and the drop of issue's queued catch-ups (DropCatchUps) take: while
// tx holds it, no catch-up of issue is claimed and none is dropped by another transaction.
func LockCatchUps(ctx context.Context, tx pgx.Tx, issue string) error {
	if err := pg.TakeLock(ctx, tx, pg.KeyOutboxCatchUp, issue); err != nil {
		return fmt.Errorf("lock the claims of the catch-ups of %s: %w", issue, err)
	}
	return nil
}

// The outer row must pass LockReadable before deletion. A live row can keep a catch-up
// even if this build cannot read its other fields. Only an absent or null resend names itself.
const outerResend = `case
		when outbox.payload->>'resend_of' is null then outbox.id
		when pg_input_is_valid(outbox.payload->>'resend_of', 'bigint') then (outbox.payload->>'resend_of')::bigint
	end`

const liveResend = `case
		when live.payload->>'resend_of' is null then live.id
		when jsonb_typeof(live.payload->'resend_of') = 'number' and pg_input_is_valid(live.payload->>'resend_of', 'bigint')
			then (live.payload->>'resend_of')::bigint
	end`

// A catch-up that carries kept decisions and one of whose telling's rows (itself, the row it
// copies, or a copy of either) holds a claim (a lease token) is kept, whatever its lease_until
// says: a lane runs the row it claimed to its settle even past its lease, and the decisions
// this one claims are that telling's to settle.
const catchUps = `kind = $1 and issue = $2 and payload->>'kind' = 'catch-up'
		and not exists (select 1 from processed_events where source = $3
			and event_id = $4 || (` + outerResend + `))
		and not (payload->'catch_up'->'kept' is not null and exists (select 1 from outbox live
			where live.kind = outbox.kind and live.issue = outbox.issue
			and (` + liveResend + `) = (` + outerResend + `)
			and live.lease_token <> ''))`

var dropCatchUpsSQL builtSQL = `delete from outbox where ` + catchUps + ` and outbox.id = any($5) and ` + outboxReadable + `
		returning id`

func (s *Postgres) DropCatchUps(ctx context.Context, tx pgx.Tx, issue string) ([]int64, error) {
	// The claims of the issue's catch-ups are serialized with this drop by an advisory lock keyed
	// by the issue, which a catch-up's claim takes too (ClaimRow). The claim check below is a
	// subquery over the outbox, and Postgres rechecks a concurrently updated row's new version
	// against the where clause, never a subquery over other rows: a delete whose statement began
	// before a lane's claim committed would wait on the claim's row lock and then delete the row it
	// had read unclaimed. Under the lock a claim either commits before the lock is taken, and the
	// delete, a statement of its own, reads the token it wrote, or it waits for this transaction
	// and claims nothing when the delete took its row. A copy a re-hold queues while this runs
	// (reholdNotice, which carries the row's claims onto it) is covered the same way: its own claim
	// waits here too.
	//
	// The lock takes no row: a lane finishing a catch-up deletes its row and then waits on the
	// decisions it claimed, which the callers of this drop have locked first (workflow.Adopt and
	// spentKept lock them through UnclaimedKept before they queue a catch-up), so a row lock here
	// would close a deadlock (TestDroppingCatchUpsWaitsOnNoRowAFinishIsDeleting). The rows
	// outboxread.LockReadable locks below are the rows the delete takes, by its own condition, so
	// it waits on no row the delete would not.
	if err := LockCatchUps(ctx, tx, issue); err != nil {
		return nil, err
	}
	locked, err := outboxread.LockReadable(ctx, tx, catchUps, string(OutboxKindNotice), issue, KeptToldSource, outboxKeyPrefix)
	if err != nil {
		return nil, fmt.Errorf("drop the queued catch-ups of %s: %w", issue, err)
	}
	rows, err := tx.Query(ctx, string(dropCatchUpsSQL), string(OutboxKindNotice), issue, KeptToldSource, outboxKeyPrefix, locked.IDs)
	if err != nil {
		return nil, fmt.Errorf("drop the queued catch-ups of %s: %w", issue, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("read the dropped catch-ups of %s: %w", issue, err)
	}
	return ids, nil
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

const heldCatchUp = `id = $1 and next_at = $2 and kind = 'notice' and payload->>'kind' = 'catch-up'`

var releaseHeldCatchUpSQL builtSQL = `update outbox set next_at = $3,
		payload = payload || jsonb_build_object('paced_turns', $4::int, 'paced_at', to_jsonb($3::timestamptz))
			|| jsonb_strip_nulls(jsonb_build_object('paced_due', $5::timestamptz, 'paced_passed_by', nullif($6::int, 0),
				'paced_left_ahead', nullif($7::int, 0), 'paced_late', nullif($8::bigint, 0)))
		where ` + heldCatchUp + ` and outbox.id = any($9) and ` + outboxReadable

// ReleaseHeldCatchUp makes the held catch-up row id due at out.At, the moment the wake pacing let
// its place out, and records that let-out on the notice for the line its wake writes: PacedAt
// becomes out.At, and PacedTurns out.Turns, the turns it waited (Notice.PacedAt). PacedAt is the
// real let-out moment for a row let out at its join too: such a row waited no turn (turns 0),
// and its line reads no wait from PacedTurns (the daemon's wakeRan), so the time from the engine's
// write to the join, which is the fact's commit, is neither a wait nor, from the let-out to the
// publish, a turn's lateness. The account of a wait — the due time, the passes, the leaves and the
// turn's lateness — is written only where it holds something, so a row let out at its join carries
// none of those keys (Notice.PacedDue). It answers whether the row was held. A row a newer
// catch-up dropped, or one let out already, is left as it is, so a let-out made twice, or made
// after the drop, changes nothing. A row this build cannot read (outboxread.LockReadable) is left
// as it is too, and answers false.
func ReleaseHeldCatchUp(ctx context.Context, tx pgx.Tx, id int64, out CatchUpLetOut) (bool, error) {
	var due any
	if !out.Due.IsZero() {
		due = out.Due.UTC()
	}
	locked, err := outboxread.LockReadable(ctx, tx, heldCatchUp, id, CatchUpHeldAt)
	if err != nil {
		return false, fmt.Errorf("release held catch-up row %d: %w", id, err)
	}
	tag, err := tx.Exec(ctx, string(releaseHeldCatchUpSQL),
		id, CatchUpHeldAt, out.At.UTC(), out.Turns, due, out.PassedBy, out.LeftAhead, int64(out.Late), locked.IDs)
	if err != nil {
		return false, fmt.Errorf("release held catch-up row %d: %w", id, err)
	}
	return tag.RowsAffected() != 0, nil
}

// CatchUpHeld is whether the catch-up row id still stands held, with no due moment
// (CatchUpHeldAt): false for a row a newer catch-up dropped and for one the wake pacing has let
// out. The daemon reads it before it gives a held row a place in the pacing's queue, so a row that
// is gone takes none.
func CatchUpHeld(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	var held bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from outbox where id = $1 and next_at = $2
		and kind = 'notice' and payload->>'kind' = 'catch-up')`, id, CatchUpHeldAt).Scan(&held); err != nil {
		return false, fmt.Errorf("read whether catch-up row %d is still held: %w", id, err)
	}
	return held, nil
}
