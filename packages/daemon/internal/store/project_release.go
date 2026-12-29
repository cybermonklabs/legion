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
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

type ProjectTaskReleaseIntent struct {
	Issue     string                     `json:"issue"`
	Task      string                     `json:"task"`
	TeamRun   string                     `json:"team_run"`
	Attempt   string                     `json:"attempt"`
	ReleaseID string                     `json:"release_id"`
	Pod       runtime.ProjectSandbox     `json:"pod"`
	Launches  []ProjectTaskReleaseLaunch `json:"launches"`
	Abort     ProjectTaskAbortState      `json:"abort,omitempty"`
}

type ProjectTaskAbortState string

const (
	ProjectTaskAbortPending   ProjectTaskAbortState = "pending"
	ProjectTaskAbortConfirmed ProjectTaskAbortState = "confirmed"
)

type ProjectTaskReleaseLaunch struct {
	Attempt    string           `json:"attempt"`
	Number     uint64           `json:"number"`
	BindingID  string           `json:"binding_id"`
	Claim      claim.Token      `json:"claim"`
	Session    string           `json:"session"`
	Tree       string           `json:"tree"`
	Generation uint64           `json:"generation"`
	Locator    *runtime.Locator `json:"locator"`
}

type ProjectReleaseClaim struct {
	Token      claim.Token
	Tree       string
	Issue      string
	Role       claim.Role
	Session    string
	State      supervise.ClaimState
	Generation uint64
	Locator    *runtime.Locator
}

func (s *Store) StartProjectRelease(ctx context.Context, dispatchProject string, now func() time.Time, bound time.Duration) (ProjectRelease, []ProjectReleaseClaim, error) {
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
			stop, err = projectReleaseStopSet(ctx, tx, project)
			return err
		})
	})
	if err != nil {
		return ProjectRelease{}, nil, fmt.Errorf("start the project release of %s: %w", project, err)
	}
	return release, stop, nil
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
	rows, err := tx.Query(ctx, `select token, tree, issue, role, session, state, generation, locator from claims
		where project = $1 and not over and state = any($2) order by token`, project, claimStateNames(supervise.LiveStates()))
	if err != nil {
		return nil, fmt.Errorf("read the claims the project release of %s stops: %w", project, err)
	}
	defer rows.Close()
	var stop []ProjectReleaseClaim
	for rows.Next() {
		var c ProjectReleaseClaim
		if err := rows.Scan(&c.Token, &c.Tree, &c.Issue, &c.Role, &c.Session, &c.State, &c.Generation, &c.Locator); err != nil {
			return nil, fmt.Errorf("read the claims the project release of %s stops: %w", project, err)
		}
		stop = append(stop, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the claims the project release of %s stops: %w", project, err)
	}
	return stop, nil
}

// RecordProjectTaskReleaseIntent saves the comparison before sending the corresponding Close.
func (s *Store) RecordProjectTaskReleaseIntent(ctx context.Context, project string, operation int64, intent ProjectTaskReleaseIntent) error {
	if operation <= 0 || intent.ReleaseID == "" || intent.Launches == nil || intent.Abort != "" {
		return ErrTaskCustodyChanged
	}
	data, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		written, err := tx.Exec(ctx, `update project_releases set result = coalesce(result, '{}'::jsonb) ||
			jsonb_build_object('task_close_intents', coalesce(result->'task_close_intents', '{}'::jsonb) ||
				jsonb_build_object($3::text, $4::jsonb))
			where project = $1 and id = $2 and finished_at is null and ended_at is null
			  and (result->'task_close_intents'->($3::text) is null or result->'task_close_intents'->($3::text) = $4::jsonb)`,
			project, operation, intent.ReleaseID, data)
		if err != nil {
			return err
		}
		if written.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return nil
	})
}

func (s *Store) ReadProjectTaskReleaseIntent(ctx context.Context, project, releaseID string) (int64, ProjectTaskReleaseIntent, error) {
	type savedIntent struct {
		operation int64
		intent    ProjectTaskReleaseIntent
	}
	saved, err := ReadOnly(ctx, s.pool, "read the exact project task release", func(ctx context.Context, tx pgx.Tx) (savedIntent, error) {
		var got savedIntent
		var data []byte
		err := tx.QueryRow(ctx, `select id, result->'task_close_intents'->($2::text) from project_releases
			where project = $1 and result->'task_close_intents' ? $2 order by id desc limit 1`, project, releaseID).Scan(&got.operation, &data)
		if errors.Is(err, pgx.ErrNoRows) {
			return savedIntent{}, nil
		}
		if err != nil {
			return savedIntent{}, err
		}
		err = json.Unmarshal(data, &got.intent)
		return got, err
	})
	return saved.operation, saved.intent, err
}

// RecordProjectTaskAbort moves the existing exact Close intent to its next Abort state.
func (s *Store) RecordProjectTaskAbort(ctx context.Context, project string, operation int64, intent ProjectTaskReleaseIntent,
	next ProjectTaskAbortState,
) error {
	if operation <= 0 || intent.ReleaseID == "" || len(intent.Launches) == 0 ||
		!(intent.Abort == "" && next == ProjectTaskAbortPending || intent.Abort == ProjectTaskAbortPending && next == ProjectTaskAbortConfirmed) {
		return ErrTaskCustodyChanged
	}
	before, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	intent.Abort = next
	after, err := json.Marshal(intent)
	if err != nil {
		return err
	}
	return Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		written, err := tx.Exec(ctx, `update project_releases
			set result = jsonb_set(result, array['task_close_intents', $3::text], $5::jsonb)
			where project = $1 and id = $2 and (ended_at is null or $6::bool)
			  and result->'task_close_intents'->($3::text) in ($4::jsonb, $5::jsonb)`,
			project, operation, intent.ReleaseID, before, after, next == ProjectTaskAbortConfirmed)
		if err != nil {
			return err
		}
		if written.RowsAffected() != 1 {
			return ErrTaskCustodyChanged
		}
		return nil
	})
}

// ProjectReleaseHasWorkerAbort tells a replay to leave its preserved worker standing.
func (s *Store) ProjectReleaseHasWorkerAbort(ctx context.Context, project string, operation int64, worker runtime.ProjectSandbox) (bool, error) {
	return ReadOnly(ctx, s.pool, "read the project release's aborted worker", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		var aborted bool
		err := tx.QueryRow(ctx, `select exists (select 1 from project_releases,
			jsonb_each(result->'task_close_intents') as intent(id, body)
			where project = $1 and project_releases.id = $2 and body ? 'abort'
			  and body->'pod'->>'UID' = $3 and body->'pod'->>'PodUID' = $4)`,
			project, operation, worker.UID, worker.PodUID).Scan(&aborted)
		return aborted, err
	})
}

const projectReleaseResultUpdate = `($2::jsonb - 'task_close_intents') ||
	case when result ? 'task_close_intents' then jsonb_build_object('task_close_intents', result->'task_close_intents')
	else '{}'::jsonb end`

func (s *Store) RecordProjectRelease(ctx context.Context, id int64, result json.RawMessage) error {
	if len(result) == 0 {
		return fmt.Errorf("record the result of project release %d: the result is empty", id)
	}
	var found bool
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update project_releases set result = `+projectReleaseResultUpdate+`
			where id = $1 and finished_at is null`, id, string(result))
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
		tag, err := tx.Exec(ctx, `update project_releases set result = `+projectReleaseResultUpdate+`, finished_at = $3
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

func (s *Store) EndedProjectReleaseIDs(ctx context.Context, project string) ([]int64, error) {
	return ReadOnly(ctx, s.pool, "read project releases ended by boot", func(ctx context.Context, tx pgx.Tx) ([]int64, error) {
		rows, err := tx.Query(ctx, `select id from project_releases where project = $1 and ended_by = $2 order by id desc`, project, ProjectReleaseEndedByBoot)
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
