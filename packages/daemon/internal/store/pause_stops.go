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

// OwePauseLaunchTx records that the pause held owes the claim of stop its launch at the pause's end: it
// ends the claim's open stop of the pause as stopped, marks its stopped stop, or writes a stopped stop
// when the pause holds none.
func OwePauseLaunchTx(ctx context.Context, tx pgx.Tx, held Pause, stop PauseStopClaim, at time.Time) error {
	if err := validPauseStopClaim(stop); err != nil {
		return err
	}
	var id int64
	var end string
	err := tx.QueryRow(ctx, `select id, coalesce(ended_as, '') from project_pause_stops
		where pause_id = $1 and claim = $2 order by id desc limit 1`, held.ID, string(stop.Claim)).Scan(&id, &end)
	switch {
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
	case err == nil && end == "":
		_, err = tx.Exec(ctx, `update project_pause_stops set ended_at = $2, ended_as = $3, launch_owed = true where id = $1`,
			id, at, string(PauseStopStopped))
	case err == nil && PauseStopEnd(end) == PauseStopStopped:
		_, err = tx.Exec(ctx, `update project_pause_stops set launch_owed = true where id = $1`, id)
	default:
		_, err = tx.Exec(ctx, `insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as, launch_owed)
			values ($1, $2, $3, $4, $5, $6, $6, $7, true)`,
			held.ID, held.Project, string(stop.Claim), stop.Issue, string(stop.Role), at, string(PauseStopStopped))
	}
	if err != nil {
		return fmt.Errorf("record that pause %d owes %s its launch: %w", held.ID, stop.Claim, err)
	}
	return nil
}

// PauseLaunch is the launch an ended pause owes a worker whose stop recorded launch_owed. Recorded
// says the project keeps a record of the worker's issue, so the resume queues the worker's start
// row; the daemon asks the launch of a worker whose issue has none.
type PauseLaunch struct {
	Claim      claim.Token
	Issue      string
	Role       claim.Role
	Tree       string
	Generation uint64
	Recorded   bool
}

func pauseLaunchesTx(ctx context.Context, tx pgx.Tx, pause int64) ([]PauseLaunch, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct on (s.claim) s.claim, s.issue, s.role, s.project, i.key is not null,
			coalesce(i.tree, ''), coalesce(i.generation, 0), coalesce(i.tree_generation, 0), c.last_start_row, c.stopped_start_row
		from project_pause_stops s
		join claims c on c.token = s.claim
		left join issues i on i.key = s.issue
		where s.pause_id = $1 and s.ended_as = $2 and s.launch_owed and s.issue <> '' and not c.over
		order by s.claim, s.id`, pause, string(PauseStopStopped))
	if err != nil {
		return nil, fmt.Errorf("read the launches pause %d owes: %w", pause, err)
	}
	defer rows.Close()
	var owed []PauseLaunch
	for rows.Next() {
		var l PauseLaunch
		var token, role, project string
		var recorded bool
		var generation, treeRun int64
		var starts supervise.Claim
		if err := rows.Scan(&token, &l.Issue, &role, &project, &recorded, &l.Tree, &generation, &treeRun,
			&starts.LastStartRow, &starts.StoppedStartRow); err != nil {
			return nil, fmt.Errorf("read the launches pause %d owes: %w", pause, err)
		}
		if starts.StopFenced() {
			continue
		}
		l.Claim, l.Role = claim.Token(token), claim.Role(role)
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

// PauseLaunches reads the launches the ended pause owes its workers.
func (s *Store) PauseLaunches(ctx context.Context, pause int64) ([]PauseLaunch, error) {
	var owed []PauseLaunch
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		owed, err = pauseLaunchesTx(ctx, tx, pause)
		return err
	})
	return owed, err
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
