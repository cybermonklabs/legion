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

type ProjectReleaseClaim struct {
	Token      claim.Token
	Tree       string
	Issue      string
	Role       claim.Role
	Session    string
	State      supervise.ClaimState
	Generation uint64
}

func (s *Store) StartProjectRelease(ctx context.Context, dispatchProject string, now func() time.Time, bound time.Duration) (ProjectRelease, []ProjectReleaseClaim, error) {
	return s.startProjectRelease(ctx, dispatchProject, 0, now, bound)
}

// StartProjectReleaseFromPause records a release only if pause is the project's open pause by the
// operator when the release commits. Resume ends no pause while a release runs, so the project is
// then paused from before the release until an explicit resume.
func (s *Store) StartProjectReleaseFromPause(ctx context.Context, dispatchProject string, pause int64, now func() time.Time, bound time.Duration) (ProjectRelease, []ProjectReleaseClaim, error) {
	return s.startProjectRelease(ctx, dispatchProject, pause, now, bound)
}

func (s *Store) startProjectRelease(ctx context.Context, dispatchProject string, pause int64, now func() time.Time, bound time.Duration) (ProjectRelease, []ProjectReleaseClaim, error) {
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return ProjectRelease{}, nil, fmt.Errorf("a project release needs its project: %w", err)
	}
	if now == nil {
		return ProjectRelease{}, nil, fmt.Errorf("a project release of %s needs a clock to read its start from", project)
	}
	if bound < 0 {
		return ProjectRelease{}, nil, fmt.Errorf("a project release of %s needs a bound that is not negative, not %s", project, bound)
	}
	var (
		release ProjectRelease
		stop    []ProjectReleaseClaim
	)
	err = pg.UntilCommitted(ctx, pg.RetryDaemonStore, s.pool, func(ctx context.Context, _ int) error {
		return TransactScoped(ctx, s.pool, "start a project release", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			stop = nil
			if pause != 0 {
				if err := pauseMismatch(ctx, tx, project, dispatchProject, pause); err != nil {
					return err
				}
			}
			startedAt := now().UTC()
			var err error
			release, err = scanProjectRelease(tx.QueryRow(ctx, `insert into project_releases (project, started_at, bound_at)
				values ($1, $2, $3) returning `+projectReleaseColumns, project, startedAt, startedAt.Add(bound)))
			if err != nil {
				return fmt.Errorf("record the release: %w", err)
			}
			stop, err = projectReleaseStopSet(ctx, tx, project)
			return err
		})
	})
	if err != nil {
		return ProjectRelease{}, nil, fmt.Errorf("start the project release of %s: %w", project, err)
	}
	return release, stop, nil
}

// PauseMismatchError refuses a release from pause Asked, which is not the project's open operator
// pause. A controller's pause is none, since it lets the controller start in the cluster that the
// release empties. Standing is the project's open pause, and the zero Pause where none is open.
type PauseMismatchError struct {
	Project  string
	Asked    int64
	Standing Pause
}

func (e *PauseMismatchError) Error() string {
	why := "the project is not paused"
	switch {
	case e.Standing.ID == e.Asked:
		why = fmt.Sprintf("the %s made that pause, and the request needs the operator's", e.Standing.By.Kind)
	case e.Standing.ID != 0:
		why = fmt.Sprintf("the project's open pause is %d", e.Standing.ID)
	}
	return fmt.Sprintf("a project release of %s from pause %d is refused: %s", e.Project, e.Asked, why)
}

// PauseRefusesProjectReleaseFrom reads whether pause is the project's open pause by the operator.
// StartProjectReleaseFromPause reads it again in the release's transaction.
func (s *Store) PauseRefusesProjectReleaseFrom(ctx context.Context, dispatchProject string, pause int64) error {
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return fmt.Errorf("a project release needs its project to read its pause: %w", err)
	}
	return TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return pauseMismatch(ctx, tx, project, dispatchProject, pause)
	})
}

func pauseMismatch(ctx context.Context, tx pgx.Tx, project, dispatchProject string, pause int64) error {
	open, paused, err := readOpenPause(ctx, tx, dispatchProject, "")
	if err != nil {
		return err
	}
	if !paused || open.ID != pause || !open.HoldsController() {
		return &PauseMismatchError{Project: project, Asked: pause, Standing: open}
	}
	return nil
}

func runningProjectReleaseTx(ctx context.Context, tx pgx.Tx, project string) (ProjectRelease, bool, error) {
	release, found, err := readProjectRelease(tx.QueryRow(ctx, newestProjectRelease, project), project)
	if err != nil || !found || !release.Runs() {
		return ProjectRelease{}, false, err
	}
	return release, true, nil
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
	rows, err := tx.Query(ctx, `select token, tree, issue, role, session, state, generation from claims
		where project = $1 and not over and state = any($2) order by token`, project, claimStateNames(supervise.LiveStates()))
	if err != nil {
		return nil, fmt.Errorf("read the claims the project release of %s stops: %w", project, err)
	}
	defer rows.Close()
	var stop []ProjectReleaseClaim
	for rows.Next() {
		var c ProjectReleaseClaim
		var generation int64
		if err := rows.Scan(&c.Token, &c.Tree, &c.Issue, &c.Role, &c.Session, &c.State, &generation); err != nil {
			return nil, fmt.Errorf("read the claims the project release of %s stops: %w", project, err)
		}
		c.Generation = uint64(generation)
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

// EndProjectReleasesAtBoot ends each release of the project that has finished, and each that a newer
// release followed. It leaves the newest release unended while that one runs: the daemon goes on with
// it.
func (s *Store) EndProjectReleasesAtBoot(ctx context.Context, project string, at time.Time) (int64, error) {
	var ended int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update project_releases set ended_at = $2, ended_by = $3
			where project = $1 and ended_at is null
				and (finished_at is not null or id < (select max(id) from project_releases where project = $1))`,
			project, at, ProjectReleaseEndedByBoot)
		ended = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("end the project releases of %s at the boot: %w", project, err)
	}
	return ended, nil
}

func (s *Store) EndedProjectReleaseIDs(ctx context.Context, project string) ([]int64, error) {
	return ReadOnly(ctx, s.pool, "read project releases ended by boot", func(ctx context.Context, tx pgx.Tx) ([]int64, error) {
		rows, err := tx.Query(ctx, `select id from project_releases where project = $1 and ended_by = $2 order by id desc`, project, ProjectReleaseEndedByBoot)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[int64])
	})
}

// UnendedProjectReleaseIDs reads the project's releases that no boot has ended yet. Only a boot ends
// a release (EndProjectReleasesAtBoot), so each of them joins EndedProjectReleaseIDs at the first boot
// after its finish.
func (s *Store) UnendedProjectReleaseIDs(ctx context.Context, project string) ([]int64, error) {
	return ReadOnly(ctx, s.pool, "read project releases no boot has ended", func(ctx context.Context, tx pgx.Tx) ([]int64, error) {
		rows, err := tx.Query(ctx, `select id from project_releases where project = $1 and ended_at is null order by id desc`, project)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[int64])
	})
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
