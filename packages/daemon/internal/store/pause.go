package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type PauseActorKind string

const (
	PauseByController PauseActorKind = "controller"
	PauseByOperator   PauseActorKind = "operator"
)

type PauseActor struct {
	Kind    PauseActorKind
	Session string
}

func (a PauseActor) validate() error {
	switch a.Kind {
	case PauseByController:
		if a.Session == "" {
			return errors.New("the controller acts on a pause from its session, and names none")
		}
	case PauseByOperator:
		if a.Session != "" {
			return fmt.Errorf("the operator acts on a pause with no session, and names %q", a.Session)
		}
	default:
		return fmt.Errorf("%q cannot act on a pause: only the controller and the operator can", a.Kind)
	}
	return nil
}

type Pause struct {
	ID      int64
	Project string
	Since   time.Time
	By      PauseActor
	Reason  string
	EndedAt time.Time
	EndedBy PauseActor
}

func (p Pause) Ended() bool { return !p.EndedAt.IsZero() }

func (p Pause) HoldsController() bool { return p.By.Kind == PauseByOperator }

type AlreadyPausedError struct {
	Standing Pause
}

func (e *AlreadyPausedError) Error() string {
	return fmt.Sprintf("project %s is already paused: pause %d, by %s, since %s",
		e.Standing.Project, e.Standing.ID, e.Standing.By.Kind, e.Standing.Since.UTC().Format(time.RFC3339))
}

type NotPausedError struct {
	Project string
}

func (e *NotPausedError) Error() string {
	return fmt.Sprintf("project %s is not paused", e.Project)
}

type ProjectReleasingError struct {
	Release ProjectRelease
}

func (e *ProjectReleasingError) Error() string {
	return fmt.Sprintf("project release %d of %s runs: it started %s and its bound is %s", e.Release.ID, e.Release.Project,
		e.Release.StartedAt.UTC().Format(time.RFC3339), e.Release.BoundAt.UTC().Format(time.RFC3339))
}

type PauseRow struct {
	Issue   string
	Kind    string
	Payload []byte
}

type PauseStopClaim struct {
	Claim      claim.Token
	Tree       string
	Issue      string
	Role       claim.Role
	Generation uint64
}

type PauseRequest struct {
	Project string
	By      PauseActor
	Reason  string
	At      time.Time
	StopRow func(pause Pause, stop PauseStopClaim) (PauseRow, error)
	Notice  func(pause Pause) (PauseRow, error)
}

func (s *Store) Pause(ctx context.Context, req PauseRequest) (Pause, []PauseStopClaim, error) {
	if err := req.By.validate(); err != nil {
		return Pause{}, nil, fmt.Errorf("pause %s: %w", req.Project, err)
	}
	if strings.TrimSpace(req.Reason) == "" {
		return Pause{}, nil, fmt.Errorf("pause %s: a pause needs a reason", req.Project)
	}
	if req.At.IsZero() || req.StopRow == nil {
		return Pause{}, nil, fmt.Errorf("pause %s: a pause needs its moment and the builder of its stop rows", req.Project)
	}
	token, err := claim.ProjectToken(req.Project)
	if err != nil {
		return Pause{}, nil, fmt.Errorf("pause %s: %w", req.Project, err)
	}
	var pause Pause
	var stops []PauseStopClaim
	err = TransactKept(ctx, s.pool, "pause", func(ctx context.Context, tx pgx.Tx) error {
		pause, stops = Pause{}, nil
		standing, open, err := readOpenPause(ctx, tx, req.Project, "")
		if err != nil {
			return err
		}
		if open {
			return &AlreadyPausedError{Standing: standing}
		}
		if running, runs, err := runningProjectReleaseTx(ctx, tx, token); err != nil {
			return err
		} else if runs {
			return &ProjectReleasingError{Release: running}
		}
		if pause, err = scanPause(tx.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, by_session, reason)
			values ($1, $2, $3, $4, $5) returning `+pauseColumns,
			req.Project, req.At, string(req.By.Kind), req.By.Session, req.Reason)); err != nil {
			return fmt.Errorf("write the pause: %w", err)
		}
		live, err := liveClaimsOf(ctx, tx, token, pause.HoldsController())
		if err != nil {
			return err
		}
		for _, stop := range live {
			if _, err := OpenPauseStopTx(ctx, tx, pause, stop, req.At); err != nil {
				return err
			}
			if err := queuePauseStopRow(ctx, tx, pause, stop, req.StopRow); err != nil {
				return err
			}
			stops = append(stops, stop)
		}
		if req.Notice != nil {
			return queuePauseNotice(ctx, tx, pause, req.Notice)
		}
		return nil
	})
	if err != nil {
		return Pause{}, nil, fmt.Errorf("pause %s: %w", req.Project, err)
	}
	return pause, stops, nil
}

func queuePauseStopRow(ctx context.Context, tx pgx.Tx, pause Pause, stop PauseStopClaim, stopRow func(Pause, PauseStopClaim) (PauseRow, error)) error {
	row, err := stopRow(pause, stop)
	if err != nil {
		return fmt.Errorf("build the stop of %s: %w", stop.Claim, err)
	}
	if row.Issue != stop.Issue && row.Issue != pause.Project {
		return fmt.Errorf("the stop of %s is keyed by %q, neither its issue %s nor the project %s", stop.Claim, row.Issue, stop.Issue, pause.Project)
	}
	_, err = insertOutboxRow(ctx, tx, pause.Project, row.Issue, IdleReleaseRow{Kind: row.Kind, Payload: row.Payload})
	return err
}

func (s *Store) AskPauseStops(ctx context.Context, pause int64, claims []PauseStopClaim, at time.Time,
	stopRow func(Pause, PauseStopClaim) (PauseRow, error)) ([]PauseStopClaim, error) {
	var asked []PauseStopClaim
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := LockPauseTx(ctx, tx, pause)
		if err != nil {
			return err
		}
		asked, err = askPauseStopsTx(ctx, tx, held, claims, at, stopRow)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("ask pause %d's stops: %w", pause, err)
	}
	return asked, nil
}

func (s *Store) AskLivePauseStops(ctx context.Context, pause int64, at time.Time,
	stopRow func(Pause, PauseStopClaim) (PauseRow, error)) ([]PauseStopClaim, error) {
	var asked []PauseStopClaim
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := LockPauseTx(ctx, tx, pause)
		if err != nil {
			return err
		}
		token, err := claim.ProjectToken(held.Project)
		if err != nil {
			return err
		}
		live, err := liveClaimsOf(ctx, tx, token, held.HoldsController())
		if err != nil {
			return err
		}
		asked, err = askPauseStopsTx(ctx, tx, held, live, at, stopRow)
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("ask pause %d's stops of the live claims: %w", pause, err)
	}
	return asked, nil
}

func askPauseStopsTx(ctx context.Context, tx pgx.Tx, held Pause, claims []PauseStopClaim, at time.Time,
	stopRow func(Pause, PauseStopClaim) (PauseRow, error)) ([]PauseStopClaim, error) {
	if held.Ended() {
		return nil, nil
	}
	var asked []PauseStopClaim
	for _, stop := range claims {
		var stopped bool
		if err := tx.QueryRow(ctx, `select exists (select 1 from project_pause_stops where pause_id = $1 and claim = $2)`,
			held.ID, string(stop.Claim)).Scan(&stopped); err != nil {
			return nil, fmt.Errorf("read pause %d's stop of %s: %w", held.ID, stop.Claim, err)
		}
		if stopped {
			continue
		}
		opened, err := OpenPauseStopTx(ctx, tx, held, stop, at)
		if err != nil {
			return nil, err
		}
		if !opened {
			continue
		}
		if err := queuePauseStopRow(ctx, tx, held, stop, stopRow); err != nil {
			return nil, err
		}
		asked = append(asked, stop)
	}
	return asked, nil
}

type ResumeRequest struct {
	Project  string
	By       PauseActor
	At       time.Time
	MarkHeld func(ctx context.Context, tx pgx.Tx, held Pause) error
	Notice   func(ended Pause) (PauseRow, error)
	// OwedStart builds the start row of a launch the pause owes a worker whose issue the project
	// records; the resume queues it in its own transaction.
	OwedStart func(ended Pause, owed PauseLaunch) (PauseRow, error)
}

type Resumed struct {
	Pause           Pause
	Cancelled       []PauseStop
	DeletedStopRows int64
	Launches        []PauseLaunch
}

func (s *Store) Resume(ctx context.Context, req ResumeRequest) (Resumed, error) {
	if err := req.By.validate(); err != nil {
		return Resumed{}, fmt.Errorf("resume %s: %w", req.Project, err)
	}
	if req.At.IsZero() {
		return Resumed{}, fmt.Errorf("resume %s: a resume needs its moment", req.Project)
	}
	var out Resumed
	err := TransactAdmission(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		out = Resumed{}
		pause, open, err := readOpenPause(ctx, tx, req.Project, " for update")
		if err != nil {
			return err
		}
		if !open {
			return &NotPausedError{Project: req.Project}
		}
		if req.MarkHeld != nil {
			if err := req.MarkHeld(ctx, tx, pause); err != nil {
				return fmt.Errorf("mark the rows pause %d holds: %w", pause.ID, err)
			}
		}
		if out.Pause, err = scanPause(tx.QueryRow(ctx, `update project_pauses
			set ended_at = $2, ended_by_kind = $3, ended_by_session = $4 where id = $1 returning `+pauseColumns,
			pause.ID, req.At, string(req.By.Kind), req.By.Session)); err != nil {
			return fmt.Errorf("end pause %d: %w", pause.ID, err)
		}
		if _, err := tx.Exec(ctx, `delete from project_pause_task_starts where pause_id = $1`, pause.ID); err != nil {
			return fmt.Errorf("clear the task starts held by pause %d: %w", pause.ID, err)
		}
		deleted, err := tx.Exec(ctx, `delete from outbox where `+pauseStopRowsOfPause+`
			and project = $2 and (lease_until is null or lease_until <= $3)`,
			pause.ID, req.Project, req.At)
		if err != nil {
			return fmt.Errorf("delete the stop rows of pause %d: %w", pause.ID, err)
		}
		out.DeletedStopRows = deleted.RowsAffected()
		rows, err := tx.Query(ctx, `update project_pause_stops set ended_at = $2, ended_as = $3
			where pause_id = $1 and ended_at is null returning `+pauseStopColumns, pause.ID, req.At, string(PauseStopCancelled))
		if err != nil {
			return fmt.Errorf("cancel the stops of pause %d: %w", pause.ID, err)
		}
		if out.Cancelled, err = scanPauseStops(rows); err != nil {
			return fmt.Errorf("cancel the stops of pause %d: %w", pause.ID, err)
		}
		if req.OwedStart != nil {
			if err := treelock.ProjectRead(ctx); err != nil {
				return err
			}
			launches, err := pauseLaunchesTx(ctx, tx, pause.ID, "")
			if err != nil {
				return err
			}
			for _, owed := range launches {
				queued, err := queueOwedStart(ctx, tx, out.Pause, owed, req.OwedStart)
				if err != nil {
					return err
				}
				if queued {
					out.Launches = append(out.Launches, owed)
				}
			}
		}
		if req.Notice != nil {
			return queuePauseNotice(ctx, tx, out.Pause, req.Notice)
		}
		return nil
	})
	if err != nil {
		return Resumed{}, fmt.Errorf("resume %s: %w", req.Project, err)
	}
	return out, nil
}

// QueueLatePauseLaunchTx records the start of a worker whose stop wrote its obligation after resume.
func QueueLatePauseLaunchTx(ctx context.Context, tx pgx.Tx, ended Pause, token claim.Token,
	start func(Pause, PauseLaunch) (PauseRow, error),
) (*PauseLaunch, error) {
	owed, err := pauseLaunchesTx(ctx, tx, ended.ID, token)
	if err != nil || len(owed) == 0 {
		return nil, err
	}
	launch := owed[0]
	queued, err := queueOwedStart(ctx, tx, ended, launch, start)
	if err != nil || !queued {
		return nil, err
	}
	return &launch, nil
}

func queueOwedStart(ctx context.Context, tx pgx.Tx, ended Pause, owed PauseLaunch, start func(Pause, PauseLaunch) (PauseRow, error)) (bool, error) {
	if !owed.Recorded {
		tag, err := tx.Exec(ctx, `update claims set boot_relaunch_owed = true
			where token = $1 and generation = $2 and state = 'queued' and locator is null and not over and not release_stopped
				and not (stopped_start_row <> 0 and last_start_row <= greatest(stopped_start_row, 0))`,
			string(owed.Claim), int64(owed.ClaimGeneration))
		if err != nil {
			return false, fmt.Errorf("record the wake pause %d owes %s: %w", ended.ID, owed.Claim, err)
		}
		return tag.RowsAffected() != 0, nil
	}
	row, err := start(ended, owed)
	if err != nil {
		return false, fmt.Errorf("build the start pause %d owes %s: %w", ended.ID, owed.Claim, err)
	}
	if row.Issue != owed.Issue {
		return false, fmt.Errorf("the start pause %d owes %s is keyed by %q, not its issue %s", ended.ID, owed.Claim, row.Issue, owed.Issue)
	}
	_, err = insertOutboxRow(ctx, tx, ended.Project, row.Issue, IdleReleaseRow{Kind: row.Kind, Payload: row.Payload})
	return err == nil, err
}

func queuePauseNotice(ctx context.Context, tx pgx.Tx, pause Pause, notice func(Pause) (PauseRow, error)) error {
	row, err := notice(pause)
	if err != nil {
		return fmt.Errorf("build the controller's notice of pause %d: %w", pause.ID, err)
	}
	if row.Issue != pause.Project {
		return fmt.Errorf("the controller's notice of pause %d is keyed by %q, not the project %s", pause.ID, row.Issue, pause.Project)
	}
	_, err = insertOutboxRow(ctx, tx, pause.Project, row.Issue, IdleReleaseRow{Kind: row.Kind, Payload: row.Payload})
	return err
}

const pauseColumns = `id, project, began_at, by_kind, by_session, reason, ended_at,
	coalesce(ended_by_kind, ''), coalesce(ended_by_session, '')`

func scanPause(row pgx.Row) (Pause, error) {
	var p Pause
	var byKind, endedByKind string
	var ended *time.Time
	if err := row.Scan(&p.ID, &p.Project, &p.Since, &byKind, &p.By.Session, &p.Reason, &ended,
		&endedByKind, &p.EndedBy.Session); err != nil {
		return Pause{}, err
	}
	p.By.Kind, p.EndedBy.Kind = PauseActorKind(byKind), PauseActorKind(endedByKind)
	p.EndedAt = orZero(ended)
	return p, nil
}

func readOpenPause(ctx context.Context, tx pgx.Tx, project, lock string) (Pause, bool, error) {
	return scanOpenPause(tx.QueryRow(ctx, `select `+pauseColumns+` from project_pauses
		where project = $1 and ended_at is null`+lock, project), project)
}

func scanOpenPause(row pgx.Row, project string) (Pause, bool, error) {
	p, err := scanPause(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Pause{}, false, nil
	}
	if err != nil {
		return Pause{}, false, fmt.Errorf("read the open pause of %s: %w", project, err)
	}
	return p, true, nil
}

func (s *Store) OpenPause(ctx context.Context, project string) (Pause, bool, error) {
	var (
		pause Pause
		open  bool
	)
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pause, open, err = readOpenPause(ctx, tx, project, "")
		return err
	})
	return pause, open, err
}

type PauseTaskStart struct {
	ID      int64
	Issue   string
	Task    string
	Attempt string
	Claim   claim.Token
	Since   time.Time
}

// ReplacePauseTaskStarts records all starts the issue's latest task reconcile found held by the
// open pause. A repeat read of the same start keeps its row and waiting time.
func (s *Store) ReplacePauseTaskStarts(ctx context.Context, pause int64, issue string, starts []PauseTaskStart, at time.Time) error {
	tasks := make([]string, len(starts))
	attempts := make([]string, len(starts))
	claims := make([]string, len(starts))
	for i, start := range starts {
		tasks[i], attempts[i], claims[i] = start.Task, start.Attempt, string(start.Claim)
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		held, err := LockPauseTx(ctx, tx, pause)
		if err != nil || held.Ended() {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from project_pause_task_starts
			where pause_id = $1 and issue = $2 and task <> all($3::text[])`, pause, issue, tasks); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into project_pause_task_starts as previous (pause_id, issue, task, attempt, claim, since)
			select $1, $2, start.task, start.attempt, start.claim, $6
			from unnest($3::text[], $4::text[], $5::text[]) as start(task, attempt, claim)
			on conflict (pause_id, issue, task) do update
				set attempt = excluded.attempt, claim = excluded.claim,
					since = case when previous.attempt = excluded.attempt then previous.since else excluded.since end
			where (previous.attempt, previous.claim) is distinct from (excluded.attempt, excluded.claim)`,
			pause, issue, tasks, attempts, claims, at)
		return err
	})
}

// PauseTaskStartsTx reads the task starts held by the pause through the caller's state transaction.
func PauseTaskStartsTx(ctx context.Context, tx pgx.Tx, pause int64) ([]PauseTaskStart, error) {
	rows, err := tx.Query(ctx, `select id, issue, claim, since from project_pause_task_starts
		where pause_id = $1 order by since, id`, pause)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (PauseTaskStart, error) {
		var start PauseTaskStart
		err := row.Scan(&start.ID, &start.Issue, &start.Claim, &start.Since)
		return start, err
	})
}

func LockPauseTx(ctx context.Context, tx pgx.Tx, id int64) (Pause, error) {
	p, err := scanPause(tx.QueryRow(ctx, `select `+pauseColumns+` from project_pauses where id = $1 for share`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Pause{}, refusedRow(supervise.RulePauseStop, "read pause %d: %w", id, err)
	}
	if err != nil {
		return Pause{}, fmt.Errorf("read pause %d: %w", id, err)
	}
	return p, nil
}

func (s *Store) PauseByID(ctx context.Context, id int64) (Pause, error) {
	var p Pause
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		p, err = scanPause(tx.QueryRow(ctx, `select `+pauseColumns+` from project_pauses where id = $1`, id))
		return err
	})
	if err != nil {
		return Pause{}, fmt.Errorf("read pause %d: %w", id, err)
	}
	return p, nil
}

func (s *Store) LastEndedPause(ctx context.Context, project string) (Pause, bool, error) {
	var p Pause
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		p, err = scanPause(tx.QueryRow(ctx, `select `+pauseColumns+` from project_pauses
			where project = $1 and ended_at is not null order by ended_at desc, id desc limit 1`, project))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Pause{}, false, nil
	}
	if err != nil {
		return Pause{}, false, fmt.Errorf("read the last pause of %s: %w", project, err)
	}
	return p, true, nil
}

func OpenOrLastPauseTx(ctx context.Context, tx pgx.Tx, project string) (Pause, bool, error) {
	p, err := scanPause(tx.QueryRow(ctx, `select `+pauseColumns+` from project_pauses
		where project = $1 order by ended_at is not null, ended_at desc, id desc limit 1`, project))
	if errors.Is(err, pgx.ErrNoRows) {
		return Pause{}, false, nil
	}
	if err != nil {
		return Pause{}, false, fmt.Errorf("read the pause of %s: %w", project, err)
	}
	return p, true, nil
}

func liveClaimsOf(ctx context.Context, tx pgx.Tx, project string, controller bool) ([]PauseStopClaim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select token, tree, issue, role, generation from claims
		where project = $1 and not over and not (state = any($2) and locator is null) order by token`, project, runsNothingStates())
	if err != nil {
		return nil, fmt.Errorf("read the live claims of %s: %w", project, err)
	}
	defer rows.Close()
	var live []PauseStopClaim
	for rows.Next() {
		var c PauseStopClaim
		var token, role string
		var generation int64
		if err := rows.Scan(&token, &c.Tree, &c.Issue, &role, &generation); err != nil {
			return nil, fmt.Errorf("read the live claims of %s: %w", project, err)
		}
		c.Claim, c.Role, c.Generation = claim.Token(token), claim.Role(role), uint64(generation)
		if !controller && claim.IsController(c.Role, c.Issue, c.Tree) {
			continue
		}
		live = append(live, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the live claims of %s: %w", project, err)
	}
	return live, nil
}
