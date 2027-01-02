package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type PauseStopEnd string

const (
	PauseStopStopped   PauseStopEnd = "stopped"
	PauseStopTakenOver PauseStopEnd = "taken_over"
	PauseStopFailed    PauseStopEnd = "failed"
	PauseStopCancelled PauseStopEnd = "cancelled"
)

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

func validPauseStopClaim(stop PauseStopClaim) error {
	controller := stop.Issue == "" && stop.Role == claim.RoleController
	if stop.Claim == "" || !(controller || (claim.IsIssueKey(stop.Issue) && claim.IsRole(stop.Role))) {
		return refusedRow(supervise.RulePauseStop, "a pause's stop names a claim, its issue and its role; it names %q, %q and %q",
			stop.Claim, stop.Issue, stop.Role)
	}
	return nil
}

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

// OwePauseLaunchTx records a launch owed by a pause's stop and reports whether it added the obligation.
// It ends the open stop, marks the stopped stop, or records a stopped stop when the pause holds none.
func OwePauseLaunchTx(ctx context.Context, tx pgx.Tx, held Pause, stop PauseStopClaim, at time.Time) (bool, error) {
	if err := validPauseStopClaim(stop); err != nil {
		return false, err
	}
	var id int64
	var end string
	var owed bool
	err := tx.QueryRow(ctx, `select id, coalesce(ended_as, ''), launch_owed from project_pause_stops
		where pause_id = $1 and claim = $2 order by id desc limit 1`, held.ID, string(stop.Claim)).Scan(&id, &end, &owed)
	switch {
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
	case err == nil && end == "":
		_, err = tx.Exec(ctx, `update project_pause_stops set ended_at = $2, ended_as = $3, launch_owed = true where id = $1`,
			id, at, string(PauseStopStopped))
	case err == nil && PauseStopEnd(end) == PauseStopStopped:
		if owed {
			return false, nil
		}
		_, err = tx.Exec(ctx, `update project_pause_stops set launch_owed = true where id = $1`, id)
	default:
		_, err = tx.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, launch_owed)
			values ($1, $2, $3, $4, $5, $6, $6, $7, true)`,
			held.ID, held.Project, string(stop.Claim), stop.Issue, string(stop.Role), at, string(PauseStopStopped))
	}
	if err != nil {
		return false, fmt.Errorf("record that pause %d owes %s its launch: %w", held.ID, stop.Claim, err)
	}
	return true, nil
}

type pauseStopReplay struct {
	token      claim.Token
	generation uint64
}

// ReplayPauseStopWrite writes the claim of an already committed late pause stop.
// The replay can preserve the claim's existing wake without recording a new one.
func ReplayPauseStopWrite(ctx context.Context, stop PauseStopClaim, write func(context.Context) error) error {
	return write(context.WithValue(ctx, pauseStopReplay{stop.Claim, stop.Generation}, true))
}

func replaysPauseStop(ctx context.Context, c supervise.Claim) bool {
	return c.State == supervise.StateQueued && c.Locator == nil && !c.ProjectReleaseStopped &&
		ctx.Value(pauseStopReplay{c.Token, c.Generation}) != nil
}

// PauseLaunch names a start owed by an ended pause. Recorded launches use the issue's outbox.
// An unrecorded launch owes a wake on the claim at ClaimGeneration.
type PauseLaunch struct {
	Claim           claim.Token
	Issue           string
	Role            claim.Role
	Tree            string
	Generation      uint64
	ClaimGeneration uint64
	Recorded        bool
}

func pauseLaunchesTx(ctx context.Context, tx pgx.Tx, pause int64, only claim.Token) ([]PauseLaunch, error) {
	rows, err := tx.Query(ctx, `select distinct on (s.claim) s.claim, s.issue, s.role, s.project, i.key is not null,
			coalesce(i.tree, ''), coalesce(i.generation, 0), coalesce(i.tree_generation, 0), c.generation
		from project_pause_stops s
		join claims c on c.token = s.claim
		left join issues i on i.key = s.issue
		where s.pause_id = $1 and s.ended_as = $2 and s.launch_owed and s.issue <> ''
			and ($3 = '' or s.claim = $3)
			and not c.over and not (c.stopped_start_row <> 0 and c.last_start_row <= greatest(c.stopped_start_row, 0))
		order by s.claim, s.id`, pause, string(PauseStopStopped), string(only))
	if err != nil {
		return nil, fmt.Errorf("read the launches pause %d owes: %w", pause, err)
	}
	defer rows.Close()
	var owed []PauseLaunch
	for rows.Next() {
		var l PauseLaunch
		var token, role, project string
		var recorded bool
		var generation, treeRun, claimGeneration int64
		if err := rows.Scan(&token, &l.Issue, &role, &project, &recorded, &l.Tree, &generation, &treeRun, &claimGeneration); err != nil {
			return nil, fmt.Errorf("read the launches pause %d owes: %w", pause, err)
		}
		l.Claim, l.Role = claim.Token(token), claim.Role(role)
		l.ClaimGeneration = uint64(claimGeneration)
		l.Recorded = recorded && claim.KeyOfProject(project, l.Issue)
		if l.Recorded {
			l.Generation = claim.StartGeneration(l.Role, l.Issue, l.Tree, uint64(generation), uint64(treeRun))
		}
		owed = append(owed, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the launches pause %d owes: %w", pause, err)
	}
	return owed, nil
}

func LockIssueForPause(ctx context.Context, tx pgx.Tx, issue string) error {
	if !claim.IsIssueKey(issue) {
		return refusedRow(supervise.RulePauseStop, "lock %q for its pause stop: not an issue key", issue)
	}
	if err := pg.TakeLock(ctx, tx, pg.KeyPauseIssue, issue); err != nil {
		return fmt.Errorf("lock %s for its pause stop: %w", issue, err)
	}
	return nil
}

func OpenPauseStopsTx(ctx context.Context, tx pgx.Tx, pause int64) ([]PauseStop, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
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

var ErrPauseCauseUnknown = errors.New("unknown pause cause")

// PauseStoppedSession uses the end the supervisor committed with this
// generation. An outstanding stop can also settle after an independent exit.
func (s *Store) PauseStoppedSession(ctx context.Context, token claim.Token, session string) (bool, error) {
	return ReadOnly(ctx, s.pool, "identify a pause-stopped conversation", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var held *bool
		err := tx.QueryRow(ctx, `select case
			when c.session_run->'pauseEnd'->>'session' = c.session
				and c.session_run->'pauseEnd'->>'generation' = c.generation::text
			then c.session_run->'pauseEnd'->>'id' = p.id::text
			when exists (select from project_pause_stops s where s.pause_id = p.id and s.claim = c.token
				and (s.ended_at is null or s.ended_as = 'stopped')) then null
			else false end
			from claims c join project_pauses p on p.project = split_part(c.issue, '-', 1) and p.ended_at is null
			where c.token = $1 and c.session = $2 and c.state = 'queued' and c.locator is null`, string(token), session).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if held == nil {
			// A pre-upgrade stop can also have acknowledged an independent
			// exit. Distinguish that ambiguity from a failed database read.
			return false, fmt.Errorf("%w for %s: the active pause has no recorded end for session %s", ErrPauseCauseUnknown, token, session)
		}
		return *held, nil
	})
}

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

const (
	pauseStopRows        = `kind = 'supervise' and payload->>'op' = 'pause_stop'`
	pauseStopRowsOfPause = pauseStopRows + ` and payload->>'pause' = $1::bigint::text`
)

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
