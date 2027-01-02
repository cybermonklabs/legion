package sessionlog

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// LaunchRequest is one fork the executor asks to be admitted before it makes it. AttemptID is the
// caller's stable identity for the attempt; a repeat of it answers the first receipt.
// WorkspaceDir is the directory a call's tool runs in. The log admits a call only in its session's
// workspace directory, and answers ErrWorkspaceChanged otherwise; other kinds leave it empty.
type LaunchRequest struct {
	AttemptID    uuid.UUID
	LaunchKind   string
	CallID       string
	Generation   int64
	CgroupID     uint64
	LauncherID   uuid.UUID
	WorkspaceDir string
}

// LaunchTicket is the receipt of an admitted attempt. It is not a fork right.
type LaunchTicket struct {
	AttemptID uuid.UUID
	Seq       int64
}

// Forker is the identity of the process that took the fork right, recorded so a later
// reconciliation can prove that exact process is gone.
type Forker struct {
	PID             int
	StartTicks      int64
	BootID          string
	PIDNamespace    uint64
	CgroupNamespace uint64
}

// DrainRequest names the sealed instance whose outside fork rights have closed.
type DrainRequest struct {
	RequestSeq  int64
	Incarnation uuid.UUID
	Generation  int64
	CgroupID    uint64
}

// Drain is the challenge a trusted observer must hold before it reads emptiness, and echo in the
// report it then writes. The log keeps one per sealed instance and request, so a retry, including
// one after the observer restarts, answers the same challenge.
type Drain struct {
	DrainID     uuid.UUID
	Cutoff      int64
	CoversSeq   int64
	RequestSeq  int64
	Incarnation uuid.UUID
	Generation  int64
	CgroupID    uint64
}

// ReserveToolAttempt admits one fork under the session lock, the reporter's current registration
// and the holder's live lease, and commits launch_reserved with it.
func (l *PG) ReserveToolAttempt(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, epoch int64, req LaunchRequest) (LaunchTicket, error) {
	var seq int64
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_reserve_tool_attempt(
				$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
			sid, reporter.ExecutorID, reporter.Incarnation, reporter.Token, epoch, req.AttemptID,
			req.LaunchKind, req.CallID, req.Generation, int64(req.CgroupID), req.LauncherID, req.WorkspaceDir)).Scan(&seq); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return LaunchTicket{}, fmt.Errorf("sessionlog: reserve attempt %s of %s: %w", req.AttemptID, sid, launchError(err))
	}
	return LaunchTicket{AttemptID: req.AttemptID, Seq: seq}, nil
}

// ConsumeLaunchTicket grants the fork right once, to the designated launcher, and records the
// forker's identity. Any repeat, a replaced reporter, a seal or a stop answers false.
func (l *PG) ConsumeLaunchTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, attemptID, launcherID uuid.UUID, f Forker) (bool, error) {
	var granted bool
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`select public.agentsession_consume_launch_ticket(
				$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			sid, reporter.ExecutorID, reporter.Incarnation, reporter.Token, attemptID, launcherID,
			int64(f.PID), f.StartTicks, f.BootID, int64(f.PIDNamespace), int64(f.CgroupNamespace))).Scan(&granted)
	})
	if err != nil {
		return false, fmt.Errorf("sessionlog: consume attempt %s of %s: %w", attemptID, sid, launchError(err))
	}
	return granted, nil
}

// AbortLaunchTicket closes a right with the proof that no fork can follow it. It is also the
// close for a consumed right whose child never came to exist.
func (l *PG) AbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, attemptID, launcherID uuid.UUID, proof string) error {
	return l.closeTicket(ctx, sid, reporter, attemptID, launcherID, "abort", proof, Forker{}, 0)
}

// HandoffLaunchTicket closes a right against the child it became, whose identity the holder read
// from that child itself. The generation still owes the evidence that the child ended, and an
// inside right of that generation is granted only to this child.
func (l *PG) HandoffLaunchTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, child Forker) error {
	return l.closeTicket(ctx, sid, reporter, attemptID, launcherID, "handoff", detail, child, 0)
}

// ExecFailedLaunchTicket closes a consumed call or helper right whose clone failed to exec, on
// the reaper's kept reading that the clone's own call leaf, leaf, held no process once the clone
// was reaped. It names no child: Go's Start gives no pid for such a clone, and none is invented.
// Nothing of the clone runs, so the right owes nothing more, but it is never recorded as a right
// that no clone used.
func (l *PG) ExecFailedLaunchTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, attemptID, launcherID uuid.UUID, detail string, leaf uint64) error {
	return l.closeTicket(ctx, sid, reporter, attemptID, launcherID, "exec_failed", detail, Forker{}, leaf)
}

func (l *PG) closeTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, attemptID, launcherID uuid.UUID, reason, detail string, child Forker, leaf uint64) error {
	var closed bool
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_close_launch_ticket(
				$1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)`,
			sid, reporter.ExecutorID, reporter.Incarnation, reporter.Token, attemptID, launcherID,
			reason, detail, int64(child.PID), child.StartTicks, child.BootID,
			int64(child.PIDNamespace), int64(child.CgroupNamespace), int64(leaf))).Scan(&closed); err != nil {
			return err
		}
		if !closed {
			return ErrNoTicket
		}
		return settleEvidence(ctx, tx, sid, reporter.ExecutorID, reporter.Incarnation)
	})
	if err != nil {
		return fmt.Errorf("sessionlog: close attempt %s of %s as %s: %w", attemptID, sid, reason, launchError(err))
	}
	return nil
}

// AdoptLaunchTicket records the child reported by the original generation's surviving reaper.
func (l *PG) AdoptLaunchTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, original, attemptID, launcherID uuid.UUID, detail string, reaper, child Forker) error {
	return l.adoptTicket(ctx, sid, reporter, original, attemptID, launcherID, "handoff", detail, reaper, child, 0)
}

// AdoptAbortLaunchTicket requires a successful abort and affirmative no-fork proof from that reaper.
func (l *PG) AdoptAbortLaunchTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, original, attemptID, launcherID uuid.UUID, proof string, reaper Forker) error {
	return l.adoptTicket(ctx, sid, reporter, original, attemptID, launcherID, "abort", proof, reaper, Forker{}, 0)
}

// AdoptExecFailedLaunchTicket closes an earlier incarnation's consumed right whose clone failed to
// exec, on its surviving reaper's kept reading of the clone's call leaf as empty. The reaper's
// identity must be the forker the right was consumed with, as for every adoption.
func (l *PG) AdoptExecFailedLaunchTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, original, attemptID, launcherID uuid.UUID, detail string, reaper Forker, leaf uint64) error {
	return l.adoptTicket(ctx, sid, reporter, original, attemptID, launcherID, "exec_failed", detail, reaper, Forker{}, leaf)
}

func (l *PG) adoptTicket(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, original, attemptID, launcherID uuid.UUID, reason, detail string, reaper, child Forker, leaf uint64) error {
	return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		var closed bool
		if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_adopt_launch_ticket(
                $1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20)`,
			sid, reporter.ExecutorID, reporter.Incarnation, reporter.Token, original, attemptID, launcherID, reason, detail,
			int64(reaper.PID), reaper.StartTicks, reaper.BootID, int64(reaper.PIDNamespace), int64(reaper.CgroupNamespace),
			int64(child.PID), child.StartTicks, child.BootID, int64(child.PIDNamespace), int64(child.CgroupNamespace),
			int64(leaf))).Scan(&closed); err != nil {
			return launchError(err)
		}
		if !closed {
			return ErrNoTicket
		}
		return settleEvidence(ctx, tx, sid, reporter.ExecutorID, original)
	})
}

// ConfirmDrained mints, or answers again, the challenge the trusted observer needs before it
// reads emptiness. It refuses while any outside right of the sealed instance can still fork.
func (l *PG) ConfirmDrained(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, req DrainRequest) (Drain, error) {
	out := Drain{RequestSeq: req.RequestSeq, Incarnation: req.Incarnation,
		Generation: req.Generation, CgroupID: req.CgroupID}
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`select drain_id, cutoff, covers_seq
			from public.agentsession_confirm_drained($1, $2, $3, $4, $5, $6, $7, $8)`,
			sid, reporter.ExecutorID, reporter.Incarnation, reporter.Token, req.RequestSeq,
			req.Incarnation, req.Generation, int64(req.CgroupID))).Scan(&out.DrainID, &out.Cutoff, &out.CoversSeq)
	})
	if err != nil {
		return Drain{}, fmt.Errorf("sessionlog: confirm drained for %s of %s: %w", req.Incarnation, sid, launchError(err))
	}
	return out, nil
}

// ConfirmIdle mints, or answers again, the challenge the reporter's own reaper must answer to
// drain its idle generation. It refuses while a stop is pending, while any right of the generation
// is open, and for a generation that is lost, fenced or not the recorded one; a generation that
// already drained answers ErrGenerationDrained.
func (l *PG) ConfirmIdle(ctx context.Context, sid uuid.UUID, reporter ExecutorCredential, generation int64) (Drain, error) {
	out := Drain{RequestSeq: 0, Incarnation: reporter.Incarnation, Generation: generation}
	err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Write(`select drain_id, cutoff, covers_seq
			from public.agentsession_confirm_idle($1, $2, $3, $4, $5)`,
			sid, reporter.ExecutorID, reporter.Incarnation, reporter.Token, generation)).Scan(&out.DrainID, &out.Cutoff, &out.CoversSeq)
	})
	if err != nil {
		return Drain{}, fmt.Errorf("sessionlog: confirm generation %d of %s idle: %w", generation, sid, launchError(err))
	}
	return out, nil
}

// settleEvidence appends evidence_settled when every obligation of the session on one incarnation
// through its watermark is discharged: no start above the cutoff, no lost generation, and no
// launch ticket that can still fork. It writes nothing when one is still owed, and nothing twice.
func settleEvidence(ctx context.Context, tx pg.Tx, sid uuid.UUID, executorID string, incarnation uuid.UUID) error {
	// The database decides what the session's obligations cover; this call is the only way to
	// raise the watermark, so nothing a caller passes can clear an obligation.
	var covered int64
	key := executorID + "/" + incarnation.String()
	if err := tx.QueryRow(ctx, pg.Write(`select public.agentsession_settle_reaper($1, $2, $3)`,
		sid, key, incarnation)).Scan(&covered); err != nil {
		return err
	}
	if covered == 0 {
		return nil
	}
	var settled int64
	var cgroupEvidence bool
	if err := tx.QueryRow(ctx, pg.Read(`with settled as (
			select coalesce(max(e.seq), 0) as seq,
				coalesce(max((e.body ->> 'covered_through')::bigint), 0) as covered
			from public.events e where e.session_id = $1 and e.kind = 'evidence_settled'
				and e.body ->> 'incarnation' = $2::text
		)
		select settled.covered,
			exists (select 1 from public.events e where e.session_id = $1 and e.kind = 'processes_ended'
				and e.body ->> 'scope' = 'session_cgroup'
                and exists (select 1 from public.executor_incarnations source
                join public.executor_incarnations target using (executor_id, host_ref)
                join public.sessions s on s.id = $1
                cross join lateral jsonb_each_text(s.reapers -> (target.executor_id || '/' || target.incarnation::text) -> 'cgroup_ids') cg
                    where source.incarnation::text = e.body ->> 'incarnation'
                        and target.incarnation::text = $2::text and cg.value = e.body ->> 'cgroup_id')
				and e.seq > settled.seq)
		from settled`, sid, incarnation)).Scan(&settled, &cgroupEvidence); err != nil {
		return err
	}
	if covered <= settled {
		return nil
	}
	basis := event.BasisGenerations
	if cgroupEvidence {
		basis = event.BasisSessionCgroup
	}
	ev, err := event.New(event.KindEvidenceSettled, event.AuthorExecutor, event.EvidenceSettled{
		Incarnation:    event.Incarnation{ExecutorID: executorID, Incarnation: incarnation},
		CoveredThrough: covered, Basis: basis})
	if err != nil {
		return err
	}
	h, err := lockHead(ctx, tx, sid, nil)
	if err != nil {
		return err
	}
	if _, err := h.insert(ctx, tx, ev); err != nil {
		return err
	}
	return commitSession(ctx, tx, h)
}

// revokeLaunchTickets closes every right of the session that was never taken, which a stop or a
// seal does before anything observes emptiness.
func revokeLaunchTickets(ctx context.Context, tx pg.Tx, sid uuid.UUID, requestSeq int64) error {
	_, err := tx.Exec(ctx, pg.Write(`select public.agentsession_revoke_launch_tickets($1, $2)`, sid, requestSeq))
	return err
}

func launchError(err error) error {
	var db *pgconn.PgError
	if errors.As(err, &db) {
		switch db.Code {
		case "P1015":
			return fmt.Errorf("%s: %w", db.Message, ErrLaunchConflict)
		case "P1016":
			return fmt.Errorf("%s: %w", db.Message, ErrNoDrain)
		case "P1017":
			return fmt.Errorf("%s: %w", db.Message, ErrNotDrained)
		case "P1026":
			return fmt.Errorf("%s: %w", db.Message, ErrAttemptOpen)
		case "P1027":
			return fmt.Errorf("%s: %w", db.Message, ErrWorkspaceChanged)
		case "P1028":
			return fmt.Errorf("%s: %w", db.Message, ErrGenerationDrained)
		}
	}
	return appendCallError(err)
}

// OpenTicket is one launch right of an incarnation that the log does not yet hold as closed:
// reserved and not taken, or consumed and owing a handoff or an abort.
type OpenTicket struct {
	AttemptID  uuid.UUID
	LauncherID uuid.UUID
	LaunchKind string
	// CallID is the call a call-kind right was taken for, and empty for any other kind.
	CallID     string
	Generation int64
	State      string
	Outside    bool
}

// OpenLaunchTickets lists the rights of one incarnation in a session that are not closed, in the
// order they were reserved. Any one of them keeps the incarnation's evidence owed, so an executor
// reads this to say whether it still owes, and to find the rights it must close on an earlier
// incarnation's behalf.
func (l *PG) OpenLaunchTickets(ctx context.Context, sid uuid.UUID, executorID string, incarnation uuid.UUID) ([]OpenTicket, error) {
	var open []OpenTicket
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		open = nil
		rows, err := tx.Query(ctx, pg.Read(`select attempt_id, launcher_id, launch_kind, coalesce(call_id, ''),
				generation, state, outside
			from public.launch_tickets
			where session_id = $1 and executor_id = $2 and incarnation = $3 and state <> 'closed'
			order by seq`, sid, executorID, incarnation))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var t OpenTicket
			if err := rows.Scan(&t.AttemptID, &t.LauncherID, &t.LaunchKind, &t.CallID,
				&t.Generation, &t.State, &t.Outside); err != nil {
				return err
			}
			open = append(open, t)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlog: read the open launch rights of %s/%s in %s: %w", executorID, incarnation, sid, err)
	}
	return open, nil
}

// LaunchRight is the log's row for one attempt's launch right, with the epoch of its reservation.
type LaunchRight struct {
	AttemptID    uuid.UUID
	ExecutorID   string
	Incarnation  uuid.UUID
	Generation   int64
	LauncherID   uuid.UUID
	Kind         string // "call", "reaper" or "helper"
	CallID       string
	State        string // "reserved", "consumed" or "closed"
	ClosedReason string // the row's closed_reason verbatim; "" unless State is "closed"
	Seq          int64  // seq of the right's launch_reserved event (launch_tickets.seq)
	Epoch        int64  // epoch of that launch_reserved event (events.epoch at that seq)
}

// LaunchRight reads one attempt's right in session sid, in one read-committed read.
// It returns ErrNoTicket when the session holds no right for the attempt.
//
// A closed right is never reopened: a close and an adoption move only a consumed right to closed,
// and a fence, a drain, a revocation and a not_started end update only rights that are not closed.
// So a closed row read once stays as it was read.
func (l *PG) LaunchRight(ctx context.Context, sid, attempt uuid.UUID) (LaunchRight, error) {
	var right LaunchRight
	err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		right = LaunchRight{}
		return tx.QueryRow(ctx, pg.Read(`select t.attempt_id, t.executor_id, t.incarnation, t.generation,
				t.launcher_id, t.launch_kind, coalesce(t.call_id, ''), t.state, coalesce(t.closed_reason, ''),
				t.seq, coalesce(ev.epoch, 0)
			from public.launch_tickets t
			left join public.events ev on ev.session_id = t.session_id and ev.seq = t.seq
			where t.session_id = $1 and t.attempt_id = $2`, sid, attempt)).Scan(&right.AttemptID, &right.ExecutorID,
			&right.Incarnation, &right.Generation, &right.LauncherID, &right.Kind, &right.CallID, &right.State,
			&right.ClosedReason, &right.Seq, &right.Epoch)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return LaunchRight{}, fmt.Errorf("sessionlog: session %s holds no launch right for attempt %s: %w", sid, attempt, ErrNoTicket)
	}
	if err != nil {
		return LaunchRight{}, fmt.Errorf("sessionlog: read the launch right %s in %s: %w", attempt, sid, err)
	}
	return right, nil
}
