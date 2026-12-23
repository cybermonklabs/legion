package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type ProjectReleaseEnder string

const ProjectReleaseEndedByBoot ProjectReleaseEnder = "boot"

var errProjectReleaseRunning = errors.New("a project release no boot has ended holds every pod of the project")

var ErrNoUnfinishedProjectRelease = errors.New("no unfinished release has that id")

func refuseWhileProjectReleasing(ctx context.Context, tx pgx.Tx, project string) error {
	var running bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from project_releases where project = $1 and ended_at is null)`,
		project).Scan(&running); err != nil {
		return fmt.Errorf("read whether a project release of %s runs: %w", project, err)
	}
	if running {
		return errProjectReleaseRunning
	}
	return nil
}

type ProjectRelease struct {
	ID         int64
	Project    string
	StartedAt  time.Time
	BoundAt    time.Time
	FinishedAt time.Time
	EndedAt    time.Time
	EndedBy    ProjectReleaseEnder
	Result     json.RawMessage
}

func (r ProjectRelease) Runs() bool { return r.FinishedAt.IsZero() && r.EndedAt.IsZero() }

type TakenOverIdleRelease struct {
	Issue string
}

type ProjectReleaseClaim struct {
	Token   claim.Token
	Tree    string
	Issue   string
	Role    claim.Role
	Session string
	State   supervise.ClaimState
}

func (s *Store) StartProjectRelease(ctx context.Context, dispatchProject string, now func() time.Time, bound time.Duration) (ProjectRelease, []TakenOverIdleRelease, []ProjectReleaseClaim, error) {
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return ProjectRelease{}, nil, nil, fmt.Errorf("a project release needs its project: %w", err)
	}
	if now == nil {
		return ProjectRelease{}, nil, nil, fmt.Errorf("a project release of %s needs a clock to read its start from", project)
	}
	if bound < 0 {
		return ProjectRelease{}, nil, nil, fmt.Errorf("a project release of %s needs a bound that is not negative, not %s", project, bound)
	}
	var (
		release   ProjectRelease
		takenOver []TakenOverIdleRelease
		stop      []ProjectReleaseClaim
	)
	err = pg.UntilCommitted(ctx, pg.RetryDaemonStore, s.pool, func(ctx context.Context, _ int) error {
		return TransactScoped(ctx, s.pool, "start a project release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			takenOver, stop = nil, nil
			if err := releasePauseRefusal(ctx, tx, project, dispatchProject); err != nil {
				return err
			}
			startedAt := now().UTC()
			var err error
			release, err = scanProjectRelease(tx.QueryRow(ctx, `insert into project_releases (project, started_at, bound_at)
				values ($1, $2, $3) returning `+projectReleaseColumns, project, startedAt, startedAt.Add(bound)))
			if err != nil {
				return fmt.Errorf("record the release: %w", err)
			}
			if takenOver, err = takeOverIdleReleases(ctx, tx, project); err != nil {
				return err
			}
			stop, err = projectReleaseStopSet(ctx, tx, project)
			return err
		})
	})
	if err != nil {
		return ProjectRelease{}, nil, nil, fmt.Errorf("start the project release of %s: %w", project, err)
	}
	return release, takenOver, stop, nil
}

type ProjectPausedError struct {
	Project string
	Pause   Pause
}

func (e *ProjectPausedError) Error() string {
	return fmt.Sprintf("a project release of %s is refused: the project is paused (pause %d)", e.Project, e.Pause.ID)
}

func (s *Store) PauseRefusesProjectRelease(ctx context.Context, dispatchProject string) error {
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return fmt.Errorf("a project release needs its project to read its pause: %w", err)
	}
	return TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return releasePauseRefusal(ctx, tx, project, dispatchProject)
	})
}

func releasePauseRefusal(ctx context.Context, tx pgx.Tx, project, dispatchProject string) error {
	open, paused, err := readOpenPause(ctx, tx, dispatchProject, "")
	if err != nil || !paused {
		return err
	}
	return &ProjectPausedError{Project: project, Pause: open}
}

func runningProjectReleaseTx(ctx context.Context, tx pgx.Tx, project string) (ProjectRelease, bool, error) {
	release, found, err := readProjectRelease(tx.QueryRow(ctx, newestProjectRelease, project), project)
	if err != nil || !found || !release.Runs() {
		return ProjectRelease{}, false, err
	}
	return release, true, nil
}

func takeOverIdleReleases(ctx context.Context, tx pgx.Tx, project string) ([]TakenOverIdleRelease, error) {
	rows, err := tx.Query(ctx, `with taken as (delete from issue_releases where project = $1
		returning issue, first_row, last_row)
		select issue, first_row, last_row from taken order by issue`, project)
	if err != nil {
		return nil, fmt.Errorf("take over the releases of %s: %w", project, err)
	}
	type takenMark struct {
		issue string
		mark  releaseMark
	}
	var marks []takenMark
	for rows.Next() {
		var taken takenMark
		if err := rows.Scan(&taken.issue, &taken.mark.first, &taken.mark.last); err != nil {
			rows.Close()
			return nil, fmt.Errorf("take over the releases of %s: %w", project, err)
		}
		marks = append(marks, taken)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("take over the releases of %s: %w", project, err)
	}
	takenOver := make([]TakenOverIdleRelease, 0, len(marks))
	for _, taken := range marks {
		if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and id between $2 and $3
			and kind in ('issue_bundle', 'issue_release')`,
			taken.issue, taken.mark.first, taken.mark.last); err != nil {
			return nil, fmt.Errorf("finish the rows of the release of %s: %w", taken.issue, err)
		}
		takenOver = append(takenOver, TakenOverIdleRelease{Issue: taken.issue})
	}
	if _, err := tx.Exec(ctx, `delete from outbox where kind = 'issue_bundle'
		and lower(split_part(issue, '-', 1)) = $1`, project); err != nil {
		return nil, fmt.Errorf("finish the queued close checks of %s: %w", project, err)
	}
	return takenOver, nil
}

func (s *Store) ProjectReleaseStopSet(ctx context.Context, project string) ([]ProjectReleaseClaim, error) {
	return ReadOnly(ctx, s.pool, "read the claims the project release of "+project+" stops",
		func(ctx context.Context, tx pgx.Tx) ([]ProjectReleaseClaim, error) {
			return projectReleaseStopSet(ctx, tx, project)
		})
}

func projectReleaseStopSet(ctx context.Context, tx pgx.Tx, project string) ([]ProjectReleaseClaim, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select token, tree, issue, role, session, state from claims
		where project = $1 and not over and state = any($2) order by token`, project, claimStateNames(supervise.LiveStates()))
	if err != nil {
		return nil, fmt.Errorf("read the claims the project release of %s stops: %w", project, err)
	}
	defer rows.Close()
	var stop []ProjectReleaseClaim
	for rows.Next() {
		var c ProjectReleaseClaim
		if err := rows.Scan(&c.Token, &c.Tree, &c.Issue, &c.Role, &c.Session, &c.State); err != nil {
			return nil, fmt.Errorf("read the claims the project release of %s stops: %w", project, err)
		}
		stop = append(stop, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the claims the project release of %s stops: %w", project, err)
	}
	return stop, nil
}

func (s *Store) RecordProjectRelease(ctx context.Context, id int64, result json.RawMessage) error {
	if len(result) == 0 {
		return fmt.Errorf("record the result of project release %d: the result is empty", id)
	}
	var found bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update project_releases set result = $2::jsonb where id = $1 and finished_at is null`, id, string(result))
		found = tag.RowsAffected() != 0
		return err
	})
	if err != nil {
		return fmt.Errorf("record the result of project release %d: %w", id, err)
	}
	if !found {
		return fmt.Errorf("record the result of project release %d: %w", id, ErrNoUnfinishedProjectRelease)
	}
	return nil
}

func (s *Store) FinishProjectRelease(ctx context.Context, id int64, result json.RawMessage, at time.Time) error {
	if len(result) == 0 {
		return fmt.Errorf("finish project release %d: the result is empty", id)
	}
	var found bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update project_releases set result = $2::jsonb, finished_at = $3
			where id = $1 and finished_at is null`, id, string(result), at)
		found = tag.RowsAffected() != 0
		return err
	})
	if err != nil {
		return fmt.Errorf("finish project release %d: %w", id, err)
	}
	if !found {
		return fmt.Errorf("finish project release %d: %w", id, ErrNoUnfinishedProjectRelease)
	}
	return nil
}

func (s *Store) EndProjectReleasesAtBoot(ctx context.Context, project string, at time.Time) (int64, error) {
	var ended int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update project_releases set ended_at = $2, ended_by = $3
			where project = $1 and ended_at is null`, project, at, ProjectReleaseEndedByBoot)
		ended = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("end the project releases of %s at the boot: %w", project, err)
	}
	return ended, nil
}

func (s *Store) ReadProjectRelease(ctx context.Context, project string) (ProjectRelease, bool, error) {
	var (
		release ProjectRelease
		found   bool
	)
	err := TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		release, found, err = s.ReadProjectReleaseTx(ctx, tx, project)
		return err
	})
	return release, found, err
}

func (s *Store) ReadProjectReleaseTx(ctx context.Context, tx pgx.Tx, project string) (ProjectRelease, bool, error) {
	return readProjectRelease(tx.QueryRow(ctx, newestProjectRelease, project), project)
}

const newestProjectRelease = `select ` + projectReleaseColumns + ` from project_releases
		where project = $1 order by id desc limit 1`

func readProjectRelease(row pgx.Row, project string) (ProjectRelease, bool, error) {
	release, err := scanProjectRelease(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ProjectRelease{}, false, nil
	}
	if err != nil {
		return ProjectRelease{}, false, fmt.Errorf("read the newest project release of %s: %w", project, err)
	}
	return release, true, nil
}

const projectReleaseColumns = `id, project, started_at, bound_at, finished_at, ended_at, coalesce(ended_by, ''), result`

func scanProjectRelease(row pgx.Row) (ProjectRelease, error) {
	var (
		release         ProjectRelease
		finished, ended *time.Time
		result          []byte
	)
	if err := row.Scan(&release.ID, &release.Project, &release.StartedAt, &release.BoundAt, &finished, &ended,
		&release.EndedBy, &result); err != nil {
		return ProjectRelease{}, err
	}
	release.FinishedAt, release.EndedAt = orZero(finished), orZero(ended)
	release.Result = json.RawMessage(result)
	return release, nil
}
