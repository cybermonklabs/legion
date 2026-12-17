package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// PauseStopEnd is how a pause's stop of one role ended (project_pause_stops.ended_as).
type PauseStopEnd string

const (
	// PauseStopStopped: the role stopped (RecordPauseStoppedTx), or stood queued with nothing to
	// stop (EndPauseStop).
	PauseStopStopped PauseStopEnd = "stopped"
	// PauseStopTakenOver: something else stopped the role first: a park, a close, a linger, an
	// operator, an earlier pause's late stop or an idle release (EndPauseStop).
	PauseStopTakenOver PauseStopEnd = "taken_over"
	// PauseStopFailed: the claim failed or retired.
	PauseStopFailed PauseStopEnd = "failed"
	// PauseStopCancelled: the resume ended the pause while the stop was still open.
	PauseStopCancelled PauseStopEnd = "cancelled"
)

// PauseStop is one stop a pause asked of one role. EndedAt is zero and End empty while it is
// open; LaunchOwed is whether the role was owed a launch when it stopped.
type PauseStop struct {
	ID         int64
	Pause      int64
	Claim      claim.Token
	Issue      string
	Role       claim.Role
	AskedAt    time.Time
	EndedAt    time.Time
	End        PauseStopEnd
	LaunchOwed bool
}

const pauseStopColumns = `id, pause_id, claim, issue, role, asked_at, ended_at, coalesce(ended_as, ''), launch_owed`

func scanPauseStops(rows pgx.Rows) ([]PauseStop, error) {
	defer rows.Close()
	var stops []PauseStop
	for rows.Next() {
		var s PauseStop
		var token, role, end string
		var ended *time.Time
		if err := rows.Scan(&s.ID, &s.Pause, &token, &s.Issue, &role, &s.AskedAt, &ended, &end, &s.LaunchOwed); err != nil {
			return nil, err
		}
		s.Claim, s.Role, s.End, s.EndedAt = claim.Token(token), claim.Role(role), PauseStopEnd(end), orZero(ended)
		stops = append(stops, s)
	}
	return stops, rows.Err()
}

// OpenPauseStopTx opens held's stop of one claim at at, unless that pause already has an open
// stop of the claim (project_pause_stops_one_open), and answers whether it opened one. The pause's
// own transaction opens one per live claim; the boot and the catch-up after a pause open one for
// a claim the pause meets later, in the transaction that queues its `pause_stop` row. The stop
// names the pause's project, whatever the issue's key names: a claim of another project's issue,
// which the operator's spawn makes under this project's token, is stopped by this project's
// pause. The table holds the stop to its pause (its foreign key on (pause_id, project)) and its
// claim to that project's token (project_pause_stops_claim_of_project).
func OpenPauseStopTx(ctx context.Context, tx pgx.Tx, held Pause, stop PauseStopClaim, at time.Time) (bool, error) {
	if err := validPauseStopClaim(stop); err != nil {
		return false, err
	}
	var id int64
	err := tx.QueryRow(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at)
		values ($1, $2, $3, $4, $5, $6) on conflict do nothing returning id`,
		held.ID, held.Project, string(stop.Claim), stop.Issue, string(stop.Role), at).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open pause %d's stop of %s: %w", held.ID, stop.Claim, err)
	}
	return true, nil
}

// validPauseStopClaim refuses a stop that does not name its claim, a claim's issue and a role. It
// is the store's own refusal of a pause stop's records (supervise.RulePauseStop), which the claim
// write a pause's stop makes reads as refused (supervise.Deps.PauseStopped).
func validPauseStopClaim(stop PauseStopClaim) error {
	if stop.Claim == "" || !claim.IsIssueKey(stop.Issue) || !claim.IsRole(stop.Role) {
		return refusedRow(supervise.RulePauseStop, "a pause's stop names a claim, its issue and its role; it names %q, %q and %q",
			stop.Claim, stop.Issue, stop.Role)
	}
	return nil
}

// EndPauseStop ends pause's open stop of token at at as end and answers whether one was open.
// The `pause_stop` executor ends a stop this way when the claim answers it is stopped other than
// by this pause's own suspension (decision 4): `taken_over` where a park, a close, the operator,
// an earlier pause's late stop or an idle release stopped it first, `failed` where it failed or
// retired, `stopped` where it is queued with nothing to stop; the resume ends them `cancelled`. A
// stop ended here owes no launch. A stop the pause's own suspension made is recorded by
// RecordPauseStoppedTx instead, with the launch it owes, and that also ends a stop the resume
// cancelled.
func (s *Store) EndPauseStop(ctx context.Context, pause int64, token claim.Token, end PauseStopEnd, at time.Time) (bool, error) {
	switch end {
	case PauseStopStopped, PauseStopTakenOver, PauseStopFailed, PauseStopCancelled:
	default:
		return false, fmt.Errorf("end pause %d's stop of %s: %q is no way a stop ends", pause, token, end)
	}
	var ended bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update project_pause_stops set ended_at = $3, ended_as = $4
			where pause_id = $1 and claim = $2 and ended_at is null`, pause, string(token), at, string(end))
		ended = tag.RowsAffected() > 0
		return err
	})
	if err != nil {
		return false, fmt.Errorf("end pause %d's stop of %s: %w", pause, token, err)
	}
	return ended, nil
}

// RecordPauseStoppedTx records that the claim stopped for held at at, and whether it was owed a
// launch, and answers whether this is the first record of that stop. The claim's newest stop of
// that pause decides how:
//
//   - open, or ended `cancelled` by the resume: it ends `stopped`, since the role did stop
//     (decision 6), and the call answers true;
//   - ended `stopped` already: the stop is on record — a stop transaction made again because the
//     answer of its commit was lost (supervise.Deps.PauseStopped), or a role stopped twice within
//     one pause — so the row stays, owing a launch where either stop owed one, and the call
//     answers false, which tells the caller its other records stand too;
//   - ended otherwise, or none: one stop already ended is written, as for the gate's own stop of
//     a launch (decision 7), so the role's newest stop is always on record, and the call answers
//     true. It names the pause's project, as OpenPauseStopTx's does.
//
// RecordPauseStopTx calls it under the issue's lock (LockIssueForPause), so two stops of one claim
// never write it side by side.
func RecordPauseStoppedTx(ctx context.Context, tx pgx.Tx, held Pause, stop PauseStopClaim, at time.Time, launchOwed bool) (bool, error) {
	if err := validPauseStopClaim(stop); err != nil {
		return false, err
	}
	var newest int64
	var end string
	err := tx.QueryRow(ctx, `select id, coalesce(ended_as, '') from project_pause_stops
		where pause_id = $1 and claim = $2 order by id desc limit 1`, held.ID, string(stop.Claim)).Scan(&newest, &end)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return false, fmt.Errorf("record pause %d's stop of %s: %w", held.ID, stop.Claim, err)
	}
	found := err == nil
	switch {
	case found && PauseStopEnd(end) == PauseStopStopped:
		_, err = tx.Exec(ctx, `update project_pause_stops set launch_owed = launch_owed or $2 where id = $1`, newest, launchOwed)
	case found && (end == "" || PauseStopEnd(end) == PauseStopCancelled):
		_, err = tx.Exec(ctx, `update project_pause_stops set ended_at = $2, ended_as = $4, launch_owed = $3 where id = $1`,
			newest, at, launchOwed, string(PauseStopStopped))
	default:
		_, err = tx.Exec(ctx, `insert into project_pause_stops
			(pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, launch_owed)
			values ($1, $2, $3, $4, $5, $6, $6, $8, $7)`,
			held.ID, held.Project, string(stop.Claim), stop.Issue, string(stop.Role), at, launchOwed, string(PauseStopStopped))
	}
	if err != nil {
		return false, fmt.Errorf("record pause %d's stop of %s: %w", held.ID, stop.Claim, err)
	}
	return !found || PauseStopEnd(end) != PauseStopStopped, nil
}

// LockIssueForPause takes the transaction-scoped advisory lock every pause stop of a claim of issue
// takes first (decision 6 of dispatch://INFRA-3759): two stops of one issue's roles then run one
// after another, and the later reads what the earlier wrote. The lock is released when tx ends.
//
// It is keyed on the issue as record.Postgres.ClaimRow keys an issue's lifecycle lane, but in
// the two-key form, pg_advisory_xact_lock(int, int): Postgres keeps the two-key space apart from
// the one-key space, where every other advisory lock of the daemon lives, so this lock can never
// be mistaken for one of those, whatever the hashes give.
//
// A key that is no issue key is refused before the lock, as the store's own refusal of a pause
// stop's records (supervise.RulePauseStop), which the claim write a pause's stop makes reads as
// refused (supervise.Deps.PauseStopped).
func LockIssueForPause(ctx context.Context, tx pgx.Tx, issue string) error {
	if !claim.IsIssueKey(issue) {
		return refusedRow(supervise.RulePauseStop, "lock %q for its pause stop: not an issue key", issue)
	}
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('legion.pause.issue'), hashtext($1::text))`, issue); err != nil {
		return fmt.Errorf("lock %s for its pause stop: %w", issue, err)
	}
	return nil
}

// OpenPauseStopsTx are pause's open stops through tx's snapshot, oldest first: the claims whose
// stop the pause still waits on, which the state names (decision 25).
func OpenPauseStopsTx(ctx context.Context, tx pgx.Tx, pause int64) ([]PauseStop, error) {
	rows, err := tx.Query(ctx, `select `+pauseStopColumns+` from project_pause_stops
		where pause_id = $1 and ended_at is null order by id`, pause)
	if err != nil {
		return nil, fmt.Errorf("read the open stops of pause %d: %w", pause, err)
	}
	stops, err := scanPauseStops(rows)
	if err != nil {
		return nil, fmt.Errorf("read the open stops of pause %d: %w", pause, err)
	}
	return stops, nil
}

// PauseStoppedClaims is every claim held's resume starts, in token order: each claim of held's
// project whose stop was recorded `stopped` while held stood — a stop of held itself, or one that
// ended at or after held began — and which still stands suspended by the daemon, as the pause's
// stop left it, with no step preparation's suspension over it. Of those it takes a claim whose
// issue the daemon records and whose issue and tree root both stand in the workflow — a status
// outOfWorkflow does not name, a phase short of done and no linger — so a resume never starts a
// backlogged issue, nor one that left the workflow or lingers while the pause stood. It takes as
// well a claim of an issue the daemon keeps no record of, an operator's own spawn, whose stop was
// owed a launch. A record another project's daemon keeps of the same key on a shared database is
// not this daemon's (internal/daemon's projectRecords.Issue). held's project is its Dispatch key,
// as the stops and the issues table hold it. outOfWorkflow is record.OutOfWorkflowStatuses, which
// the store does not restate.
func (s *Store) PauseStoppedClaims(ctx context.Context, held Pause, outOfWorkflow []string) ([]claim.Token, error) {
	return ReadOnly(ctx, s.pool, "read the claims a pause stopped", func(ctx context.Context, tx pgx.Tx) ([]claim.Token, error) {
		return PauseStoppedClaimsTx(ctx, tx, held, outOfWorkflow)
	})
}

// PauseStoppedClaimsTx reads PauseStoppedClaims through the caller's transaction.
func PauseStoppedClaimsTx(ctx context.Context, tx pgx.Tx, held Pause, outOfWorkflow []string) ([]claim.Token, error) {
	rows, err := tx.Query(ctx, `select distinct s.claim from project_pause_stops s
		join claims c on c.token = s.claim
		left join issues i on i.key = s.issue and i.project = s.project
		left join issues root on root.key = i.tree
		where s.project = $1 and (s.pause_id = $2 or s.ended_at >= $3) and s.ended_as = $4
			and c.state = $5 and c.suspended_by = $6 and not c.step_suspended
			and ((i.key is null and s.launch_owed) or
				(i.status <> all($7) and i.phase <> 'done' and i.linger_until is null and i.backlog_paused_at is null
				and root.status <> all($7) and root.phase <> 'done' and root.linger_until is null and root.backlog_paused_at is null))
		order by s.claim`, held.Project, held.ID, held.Since, string(PauseStopStopped),
		string(supervise.StateSuspended), string(supervise.SuspendedByDaemon), outOfWorkflow)
	if err != nil {
		return nil, fmt.Errorf("read the claims pause %d stopped: %w", held.ID, err)
	}
	tokens, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the claims pause %d stopped: %w", held.ID, err)
	}
	stopped := make([]claim.Token, len(tokens))
	for i, token := range tokens {
		stopped[i] = claim.Token(token)
	}
	return stopped, nil
}

// StoppedByAPause is the id of the pause whose stop of claim token is the claim's newest stop that
// ended `stopped`, whichever pause made it, and 0 where none did. It is the stop heldMessageOwed
// reads (internal/daemon's outbox.heldMessageOwed, the one statement of the held role message's
// debt, R4 of dispatch://INFRA-3759): a role message a pause held is owed to a role a pause stopped
// until the role's session holds its topic. A later stop of the claim that is still open, or that
// ended any other way, is passed over: a cancelled stop stopped nothing, and what a taken-over or
// failed one signals, the claim's state already says. It reads no ready: an agent the resume
// starts says it is ready (supervise.SaidReady) before its plugin claims the role's Envoy topic,
// and the message is still owed in that gap.
func (s *Store) StoppedByAPause(ctx context.Context, token claim.Token) (int64, error) {
	var pause int64
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select coalesce((select s.pause_id from project_pause_stops s
			where s.claim = $1 and s.ended_as = $2 order by s.id desc limit 1), 0)`,
			string(token), string(PauseStopStopped)).Scan(&pause)
	})
	if err != nil {
		return 0, fmt.Errorf("read the newest pause that stopped %s: %w", token, err)
	}
	return pause, nil
}

// pauseStopRows is the predicate of the outbox's `pause_stop` rows (a `supervise` row whose op is
// `pause_stop`, record.SuperviseRequest), written once for every statement that reads or writes
// them; pauseStopRowsOfPause narrows it to the rows of the pause its statement binds as $1.
const (
	pauseStopRows        = `kind = 'supervise' and payload->>'op' = 'pause_stop'`
	pauseStopRowsOfPause = pauseStopRows + ` and payload->>'pause' = $1::bigint::text`
)

// ExpeditePauseStopRowsTx makes due at at every `pause_stop` row of the claim of issue's role that
// waits for a later moment, and answers the keys of the rows it moved, each once: a stop the claim
// held for its turn retries on a bounded wait (the outbox's pauseStop), and the stop transaction
// that records the claim stopped makes its row due at once, so it ends within a lane's wake of
// the turn's end (decision 4). The claim's rows are those of project, the Dispatch key, that its
// outbox runs: keyed by issue, or keyed by the project and naming issue in their payload
// (record.SuperviseRequest.Issue), as the row of a claim of another project's issue is. The
// caller wakes the lifecycle lane of each key once the transaction commits.
func ExpeditePauseStopRowsTx(ctx context.Context, tx pgx.Tx, project, issue string, role claim.Role, at time.Time) ([]string, error) {
	rows, err := tx.Query(ctx, `update outbox set next_at = $4
		where `+pauseStopRows+` and project = $1 and (issue = $2 or payload->>'issue' = $2)
		and payload->>'role' = $3 and next_at > $4 returning issue`,
		project, issue, string(role), at)
	if err != nil {
		return nil, fmt.Errorf("make the pause stops of %s's %s due: %w", issue, role, err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("make the pause stops of %s's %s due: %w", issue, role, err)
	}
	slices.Sort(keys)
	return slices.Compact(keys), nil
}

// ExpeditePauseStops makes due at at every `pause_stop` row of pause that waits for a later
// moment, whatever its key (pause.StopKey in internal/pause), and answers how many it moved. A
// stop its claim held for a turn or a launch waits on the row's bounded retry (the outbox's
// pauseStop) while the hold itself lives in the machine's memory, which a restart loses: the boot
// of a paused project makes each of those rows due, so its stop is asked again as soon as the
// outbox runs and the restarted machine holds it again (decision 4 of dispatch://INFRA-3759: a
// restart holds the stop again).
func (s *Store) ExpeditePauseStops(ctx context.Context, pause int64, at time.Time) (int64, error) {
	var moved int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update outbox set next_at = $2
			where `+pauseStopRowsOfPause+` and next_at > $2`,
			pause, at)
		moved = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("make the stops of pause %d due: %w", pause, err)
	}
	return moved, nil
}
