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
	"github.com/sjawhar/legion/daemon/internal/store/outboxread"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type ProjectReleaseEnder string

const ProjectReleaseEndedByBoot ProjectReleaseEnder = "boot"

// errProjectReleaseRunning is a pod release or left-pod close refused because the project
// release holds every pod of the project until a boot ends it.
var errProjectReleaseRunning = errors.New("a project release no boot has ended holds every pod of the project")

// ErrNoUnfinishedProjectRelease is a write of a release's record refused because no release of its
// id is unfinished (RecordProjectRelease, FinishProjectRelease): it finished already, or no
// release holds that id. No later try of the same write changes that.
var ErrNoUnfinishedProjectRelease = errors.New("no unfinished release has that id")

// refuseWhileProjectReleasing checks for a project release no boot has ended, whether or not it
// has finished its acts. The caller holds the project barrier, which StartProjectRelease also
// takes. A pod release or close that reached the barrier first is taken over; one that reached
// it after the project release committed is refused before deciding or writing anything.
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

// ProjectRelease is one project release as its record holds it (project_releases): its id, the
// project in the claim token's spelling (claims.project), when it started, the time it deletes
// every pod still waiting (BoundAt), when it finished its acts and when a boot ended it, each zero
// until it happens, who ended it ("" until a boot did, then ProjectReleaseEndedByBoot), and its
// result as the release last wrote it. The result is the daemon's own JSON, which the store keeps
// and never reads: an object, `{}` until the release first records one.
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

// Runs is whether the release's acts still run: it has not finished them and no boot has ended
// it. A release reads each pod's unpushed work through a running role and asks its roles to push
// until it finishes; from then on it reads, asks, stops and deletes nothing more, and only its
// mark, which holds every start until the next boot, stands (internal/daemon's projectRelease). A
// pause is refused while a release runs (ProjectReleasingError) and taken once it finished.
func (r ProjectRelease) Runs() bool { return r.FinishedAt.IsZero() && r.EndedAt.IsZero() }

// TakenOverIdleRelease names an issue whose unowned pod release StartProjectRelease took over.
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

// StartProjectRelease records a project release of dispatchProject, the project's Dispatch key,
// and returns the unowned pod releases it took over and the claims it is to stop. It finishes
// readable release rows and pending left-pod workspace checks without acting on them, since
// this release takes over their pods. The stop set names every live process or launch of the
// project in token order, not the queued claims an earlier project release stopped.
//
// It takes the project barrier exclusive before reading the pause, writing the release,
// taking over pod work, and reading the stop set. An open pause that committed first refuses
// the release with *ProjectPausedError. A pause that comes after the release reads the release
// and is refused while it runs (*ProjectReleasingError).
//
// It runs until one run commits (pg.UntilCommitted), since its caller must know its outcome.
// Each run writes and reads everything again, so what it answers is the committed run's. Each run
// reads its start from now and counts the bound from that start, so the record's start and bound
// are the committed run's, and a run that did not commit takes nothing of the bound. It answers
// pg.ErrCommitOutcomeUnknown when ctx ends, or the pool closes, before the store says a run's
// outcome, and that run's record, which Runs, may then stand.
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
			// Read in each run, once its wait for the barrier is over, so neither that wait nor a
			// run the store refused and ran again costs the release any of its bound, which counts
			// from the run that commits.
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

// ProjectPausedError names the open pause that refused the project release before it wrote
// anything. A pause can stop the roles the release needs to read and ask to push unpushed work.
type ProjectPausedError struct {
	Project string
	Pause   Pause
}

func (e *ProjectPausedError) Error() string {
	return fmt.Sprintf("a project release of %s is refused: the project is paused (pause %d)", e.Project, e.Pause.ID)
}

// PauseRefusesProjectRelease reads the same active pause as StartProjectRelease. It is used
// by a dry run or before the release sets its mark; the write rechecks under the barrier.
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

// runningProjectReleaseTx is project's release whose acts still run (ProjectRelease.Runs), read
// in the caller's transaction, and whether one runs. The pause's transaction reads it under the
// project barrier, which StartProjectRelease takes too, so a release whose record committed
// before that read is found, and one that starts after it reads the pause (releasePauseRefusal).
func runningProjectReleaseTx(ctx context.Context, tx pgx.Tx, project string) (ProjectRelease, bool, error) {
	release, found, err := readProjectRelease(tx.QueryRow(ctx, newestProjectRelease, project), project)
	if err != nil || !found || !release.Runs() {
		return ProjectRelease{}, false, err
	}
	return release, true, nil
}

// takeOverIdleReleases clears the project's unowned pod release marks and finishes their
// readable lifecycle rows within each mark's issued range, leaving other work intact. It then
// finishes the project's remaining readable workspace checks, such as a left-pod close with
// no mark. Both passes use the project barrier held by StartProjectRelease.
func takeOverIdleReleases(ctx context.Context, tx pgx.Tx, project string) ([]TakenOverIdleRelease, error) {
	rows, err := tx.Query(ctx, `with taken as (
		delete from issue_releases where project = $1 and kind = $2 returning issue, first_row, last_row)
		select issue, first_row, last_row from taken order by issue`, project, releaseKindUnowned)
	if err != nil {
		return nil, fmt.Errorf("take over the pod releases of %s: %w", project, err)
	}
	type takenMark struct {
		issue       string
		first, last int64
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (takenMark, error) {
		var mark takenMark
		err := row.Scan(&mark.issue, &mark.first, &mark.last)
		return mark, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the pod releases of %s that were taken over: %w", project, err)
	}
	takenOver := make([]TakenOverIdleRelease, 0, len(marks))
	for _, mark := range marks {
		if err := dropTakenReleaseRows(ctx, tx, mark.issue, mark.first, mark.last); err != nil {
			return nil, err
		}
		takenOver = append(takenOver, TakenOverIdleRelease{Issue: mark.issue})
	}
	if err := dropProjectCloseChecks(ctx, tx, project); err != nil {
		return nil, err
	}
	return takenOver, nil
}

const takenReleaseRows = `issue = $1 and id between $2 and $3 and lane = 'lifecycle'
	and kind in ('issue_bundle', 'issue_release')`

var dropTakenReleaseRowsSQL = `delete from outbox where ` + takenReleaseRows + ` and id = any($4) and ` + outboxReadable

func dropTakenReleaseRows(ctx context.Context, tx pgx.Tx, issue string, first, last int64) error {
	locked, err := outboxread.LockReadable(ctx, tx, takenReleaseRows, issue, first, last)
	if err == nil && len(locked.IDs) != 0 {
		_, err = tx.Exec(ctx, dropTakenReleaseRowsSQL, issue, first, last, locked.IDs)
	}
	if err != nil {
		return fmt.Errorf("finish the rows of the idle release of %s: %w", issue, err)
	}
	return nil
}

const projectCloseChecks = `lane = 'lifecycle' and kind = 'issue_bundle' and lower(split_part(issue, '-', 1)) = $1`

var dropProjectCloseChecksSQL = `delete from outbox where ` + projectCloseChecks + ` and id = any($2) and ` + outboxReadable

func dropProjectCloseChecks(ctx context.Context, tx pgx.Tx, project string) error {
	locked, err := outboxread.LockReadable(ctx, tx, projectCloseChecks, project)
	if err == nil && len(locked.IDs) != 0 {
		_, err = tx.Exec(ctx, dropProjectCloseChecksSQL, project, locked.IDs)
	}
	if err != nil {
		return fmt.Errorf("finish the queued close checks of %s: %w", project, err)
	}
	return nil
}

func (s *Store) ProjectReleaseStopSet(ctx context.Context, project string) ([]ProjectReleaseClaim, error) {
	return ReadOnly(ctx, s.pool, "read the claims the project release of "+project+" stops",
		func(ctx context.Context, tx pgx.Tx) ([]ProjectReleaseClaim, error) {
			return projectReleaseStopSet(ctx, tx, project)
		})
}

// projectReleaseStopSet is every claim of project stored in a state whose process is up or coming
// up (supervise.LiveStates), in token order: a project release's stop set (StartProjectRelease).
// The states are supervise's, bound as text (claimStateNames). The `not over` predicate lets
// the statement use claims_live rather than reading every claim of the project.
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

// RecordProjectRelease writes result over the result the release of id recorded before, while
// the release has not finished: the result grows as the release acts, and a reader of the record
// sees the newest of it. A release that finished, or an id no release holds, is refused, since a
// result written after the finish would change what the finish recorded.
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

// FinishProjectRelease records that the release of id finished its acts at at, with result, its
// last, in one write, so no reader sees a release finished beside a result older than its end. A
// release already finished, or an id no release holds, is refused.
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

// EndProjectReleasesAtBoot ends every release of project that no boot has ended yet, finished or
// not, stamping at and ProjectReleaseEndedByBoot on each, and answers how many it ended. The boot
// calls it right after the migration and before anything of the workflow runs: a release lives
// in the process that started it, so a row no boot has ended is one an earlier process left, and
// its holds on every start end with that process. The queued claims it stopped keep their
// `release_stopped` marks for the boot's own start decision.
//
// It ends the project's rows alone. One database can hold the records of several projects'
// daemons, and the boot of one ends no release another daemon is running.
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

// ReadProjectReleaseTx is ReadProjectRelease through tx, for a reader whose answer must come from
// the same snapshot as everything else it reads: the state route's (api.State.ProjectRelease).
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
