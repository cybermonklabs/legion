package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/stateevent"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type ProjectReleaseEnder string

const ProjectReleaseEndedByBoot ProjectReleaseEnder = "boot"

var errProjectReleaseRunning = errors.New("an active project release holds the project's pods")

var ErrNoUnfinishedProjectRelease = errors.New("no unfinished release has that id")

func refuseWhileProjectReleasing(ctx context.Context, tx pgx.Tx, project string) error {
	_, active, err := runningProjectReleaseTx(ctx, tx, project)
	if err != nil {
		return err
	}
	if active {
		return errProjectReleaseRunning
	}
	return nil
}

type ProjectRelease struct {
	ID         int64
	Project    string
	Owner      string
	State      string
	StartedAt  time.Time
	BoundAt    time.Time
	FinishedAt time.Time
	EndedAt    time.Time
	EndedBy    ProjectReleaseEnder
	Result     json.RawMessage
}

func (r ProjectRelease) Runs() bool { return r.State == "active" }

type ProjectReleaseClaim struct {
	Token   claim.Token
	Tree    string
	Issue   string
	Role    claim.Role
	Session string
	State   supervise.ClaimState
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
			if active, runs, err := runningProjectReleaseTx(ctx, tx, project); err != nil {
				return err
			} else if runs {
				return &ProjectReleasingError{Release: active}
			}
			startedAt := now().UTC()
			var err error
			release, err = scanProjectRelease(tx.QueryRow(ctx, `insert into project_releases (project, started_at, bound_at)
				values ($1, $2, $3) returning `+projectReleaseColumns, project, startedAt, startedAt.Add(bound)))
			if err != nil {
				return fmt.Errorf("record the release: %w", err)
			}
			if err := queueReleaseDisposition(ctx, tx, release, startedAt); err != nil {
				return err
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

func runningProjectReleaseTx(ctx context.Context, tx pgx.Tx, project string) (ProjectRelease, bool, error) {
	release, found, err := ReleaseEpisodeTx(ctx, tx, project)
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
		tag, err := tx.Exec(ctx, `update project_releases set result = $2::jsonb where id = $1 and state = 'active'`, id, string(result))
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
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		release, err := scanProjectRelease(tx.QueryRow(ctx, `update project_releases set result = $2::jsonb, finished_at = $3,
			state = case
				when coalesce($2::jsonb->>'failure', '') <> '' then 'failed'
				when jsonb_path_exists($2::jsonb, '$.sandboxes[*] ? (@.outcome != "deleted")') then 'needs_operator'
				else 'completed'
			end
			where id = $1 and state = 'active'
			returning `+projectReleaseColumns, id, string(result), at))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNoUnfinishedProjectRelease
		}
		if err != nil {
			return err
		}
		return queueReleaseDisposition(ctx, tx, release, at)
	})
	if err != nil {
		return fmt.Errorf("finish project release %d: %w", id, err)
	}
	return nil
}

func (s *Store) EndProjectReleasesAtBoot(ctx context.Context, project string, at time.Time) (int64, error) {
	var ended int64
	err := Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `with suspended as (
			update project_releases set ended_at = $2, ended_by = $3, state = 'suspended'
			where project = $1 and state = 'active' returning project, id, state
		)
		insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select $4, upper(project), jsonb_build_object('project', project, 'episode', id, 'state', state), 0, $2, ''
		from suspended`, project, at, ProjectReleaseEndedByBoot, stateevent.KindReleaseDisposition)
		ended = tag.RowsAffected()
		if err != nil {
			return err
		}
		return WakeReleaseHeldRows(ctx, tx, strings.ToUpper(project), at)
	})
	if err != nil {
		return 0, fmt.Errorf("end the project releases of %s at the boot: %w", project, err)
	}
	return ended, nil
}

func queueReleaseDisposition(ctx context.Context, tx pgx.Tx, release ProjectRelease, at time.Time) error {
	_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ($1, upper($2), jsonb_build_object('project', $2, 'episode', $3::bigint, 'state', $4::text), 0, $5, '')`,
		stateevent.KindReleaseDisposition, release.Project, release.ID, release.State, at)
	return err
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
	return ReleaseEpisodeTx(ctx, tx, project)
}

func ReleaseEpisodeTx(ctx context.Context, tx pgx.Tx, project string) (ProjectRelease, bool, error) {
	return readProjectRelease(tx.QueryRow(ctx, newestProjectRelease, project), project)
}

func WakeReleaseHeldRows(ctx context.Context, tx pgx.Tx, dispatchProject string, at time.Time) error {
	_, err := tx.Exec(ctx, `update outbox set next_at = least(next_at, $2)
		where project = $1 and last_error like 'outbox row %: the project release holds every start%'`, dispatchProject, at)
	return err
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

const projectReleaseColumns = `id, project, owner, state, started_at, bound_at, finished_at, ended_at, coalesce(ended_by, ''), result`

func scanProjectRelease(row pgx.Row) (ProjectRelease, error) {
	var (
		release         ProjectRelease
		finished, ended *time.Time
		result          []byte
	)
	if err := row.Scan(&release.ID, &release.Project, &release.Owner, &release.State, &release.StartedAt, &release.BoundAt, &finished, &ended,
		&release.EndedBy, &result); err != nil {
		return ProjectRelease{}, err
	}
	release.FinishedAt, release.EndedAt = orZero(finished), orZero(ended)
	release.Result = json.RawMessage(result)
	return release, nil
}
