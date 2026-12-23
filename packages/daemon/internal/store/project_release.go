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

// errProjectReleaseRunning is the release of a pod no claim owns, or the close of a left pod,
// refused because the project has a project release no boot has ended (ReleaseIdleIssue): that
// release holds every pod of the project until the daemon's next boot, and a release started
// beside it would read workspaces and delete pods the project release has already taken over.
var errProjectReleaseRunning = errors.New("a project release no boot has ended holds every pod of the project")

// ErrNoUnfinishedProjectRelease is a write of a release's record refused because no release of its
// id is unfinished (RecordProjectRelease, FinishProjectRelease): it finished already, or no
// release holds that id. No later try of the same write changes that.
var ErrNoUnfinishedProjectRelease = errors.New("no unfinished release has that id")

// refuseWhileProjectReleasing is ReleaseIdleIssue's refusal while project has a project release
// no boot has ended (project_releases.ended_at null), finished or not, read in tx,
// ReleaseIdleIssue's transaction, after the project barrier that transaction takes first:
// errProjectReleaseRunning while one stands, the read's error where the read failed, and nil
// otherwise. Neither the release of a pod no claim owns nor a close of an issue's pod starts while
// such a project release stands: the transaction refuses before it reads the view or decides
// anything, since that release holds every pod of the project until the daemon's next boot.
func refuseWhileProjectReleasing(ctx context.Context, tx pgx.Tx, project string) error {
	// A project release no boot has ended holds every pod of the project, and its own start
	// takes this same barrier (StartProjectRelease), so the two commit in a line: a tick that
	// read the daemon's mark before the release set it, and reached here after the release's
	// take-over committed, finds the release's row and starts no release beside it. One that
	// commits first is taken over by the release's own transaction.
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

// TakenOverIdleRelease is one release of a pod no claim owns that the project release took over
// as it started (StartProjectRelease): the issue whose pod it was releasing. Such a release stops
// no role, so taking it over leaves no claim to start again.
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
// started when a run of its write reads now and bound bound after that start, in one transaction
// with the two things the release must read from that same moment. The release's record, its
// take-over and its stop set are of the claim token's spelling of the project
// (claim.ProjectToken, claims.project), and its refusal reads the project's pause by the key
// (releasePauseRefusal). A release whose key spells no token, with no clock or with a negative
// bound is refused before anything is written.
//
// It takes over every release of a pod no claim owns that the project has in flight: each
// issue_releases mark of the project is deleted, and the outbox rows of that release still
// queued — its workspace check (issue_bundle) and its teardown (issue_release), every one of them
// inside the mark's own range (releaseMark.holds) — are finished without acting, which for an
// outbox row is its delete. No workspace is read and no pod torn down by them after this. A row of
// that release a lane is running now finds no mark when it next asks (IssueRelease), which is the
// release being over, so it acts on nothing more either. The queued workspace check of a left
// pod's close is finished too (takeOverIdleReleases). It answers each release it took over.
//
// It answers the stop set as well: every claim of the project stored running or starting, in
// token order, read as the last statement of the transaction. That set is the one the release
// stops, and no later read. The release's stop leaves each of them queued over the session it
// kept and marks it release_stopped (supervise.Claim.ProjectReleaseStopped), the mark the next
// boot reads to start it again.
//
// The transaction takes the project barrier exclusive first (TransactScoped), as every writer of
// a release's mark does (ReleaseIdleIssue, CancelIssueRelease, IssueRelease), so the
// take-over and a mark being written or cancelled commit in a line and none is half taken over.
// The pause's transaction takes it too (Pause), so the read of the project's pause that comes next
// (releasePauseRefusal) and a pause commit in a line: a pause that committed first refuses this
// release with a *ProjectPausedError before anything is written, and a pause that comes after it
// reads this release's record and is refused (ProjectReleasingError).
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

// ProjectPausedError is a project release refused because the project is paused. Without a running
// role, the release uses the launcher's ordinary workspace read, which includes local tags and
// clone-made side heads but has no issue attribution, and it deletes without asking a role to
// push. A pause has stopped every role of the project, so the work its roles did not push is on
// their pods' disks until a role runs again. So the release is refused before it records, stops or
// deletes anything.
type ProjectPausedError struct {
	Project string
	Pause   Pause
}

func (e *ProjectPausedError) Error() string {
	return fmt.Sprintf("a project release of %s is refused: the project is paused (pause %d)", e.Project, e.Pause.ID)
}

// PauseRefusesProjectRelease is the *ProjectPausedError with which the project's pause refuses a
// project release of dispatchProject, the project's Dispatch key, read in a read-only transaction
// of its own, and nil while no pause stands (releasePauseRefusal). The release asks it before it
// sets its mark, and a dry run before it reads anything; StartProjectRelease asks the same again
// inside its own transaction, across which no pause commits. A key that spells no token
// (claim.ProjectToken) is refused.
func (s *Store) PauseRefusesProjectRelease(ctx context.Context, dispatchProject string) error {
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return fmt.Errorf("a project release needs its project to read its pause: %w", err)
	}
	return TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return releasePauseRefusal(ctx, tx, project, dispatchProject)
	})
}

// releasePauseRefusal reads in tx whether the project's pause refuses a project release of
// project, the claim token's spelling of dispatchProject: the open pause, read by dispatchProject,
// the Dispatch key its row holds. It answers the *ProjectPausedError that refuses the release, a
// read that failed, or nil while no pause stands.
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

// takeOverIdleReleases deletes every mark of a release of a pod no claim owns of project and
// finishes the rows of each that are still queued, without acting (StartProjectRelease), and
// answers the releases it took over in issue order. It finishes the same way the workspace check
// of each queued close of a pod whose issue left the workflow (the daemon's leftPodCloseRows),
// which is written with no mark: the release, which holds that check, stops the pod's roles and
// deletes the pod or leaves it for an operator, so the check would read a pod the release took
// away, decline the close because no role runs to read through, and hold the issue under a streak
// that no pass of the pod rule ends, since no pass visits an issue with no Sandbox. The first pass
// after the next boot decides again each such pod that still stands.
//
// Two of its deletes overlap on the workspace checks (issue_bundle). The last statement finishes
// every queued check whose key is of the project (claim.KeyOfProject, project being the claim
// token's spelling), a marked release's and an unmarked close's alike. A claim of the project does
// not make a check the project's: the operator's spawn of another project's issue makes such a
// claim, and that project's daemon, which may share this database, runs every row the issue's key
// names, its own release's workspace check among them, whose delete here would leave that
// release's teardown to delete the pod with its workspace unread. The delete of each mark's own
// rows keeps issue_bundle among its kinds only for an older mark written before insertOutboxRow
// refused a row keyed by another project's issue, the operator's spawn of it: that mark's check
// is keyed by that issue, not by a key of the project, so the last statement leaves it and only
// the mark's delete finishes it. Since insertOutboxRow refuses a row keyed by another project's
// issue, no mark written now has such a check.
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
		// The kinds are the release's own rows and nothing else (daemon's unownedReleaseRows), so
		// a row of the issue another transaction numbered inside the range — a delivery, a start —
		// is left to run. issue_bundle stays among the kinds only for an older mark written before
		// insertOutboxRow refused a row keyed by another project's issue, whose check only this
		// delete finishes; the function's doc says why.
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

// projectReleaseStopSet is every claim of project stored in a state whose process is up or coming
// up (supervise.LiveStates), in token order: a project release's stop set (StartProjectRelease).
// The states are supervise's, bound as text (claimStateNames), so the store names none of them
// itself. None of them is over (an over claim is queued), so the read says `not over` too, which
// lets it read through claims_live, the project's live claims, rather than every claim of the
// project.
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
// its holds on every start end with that process. The claims it stopped stay queued and marked
// release_stopped (supervise.Claim.ProjectReleaseStopped), which is what the boot reads to start
// them again (workflow's booted), so nothing of them is lost here.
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
