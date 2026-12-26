package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type visibilityStateColumns struct {
	closing  *bool
	revision *int64
}

func (c visibilityStateColumns) into(key string, closing *bool, revision *int64) error {
	if c.closing == nil || c.revision == nil {
		return fmt.Errorf("%w: %s", ErrProjectVisibilityStateMissing, key)
	}
	*closing, *revision = *c.closing, *c.revision
	return nil
}

func raiseWithin(ctx context.Context, pool *store.Pool, key string, above int64, lockBound time.Duration) error {
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", max(lockBound.Milliseconds(), 1))); err != nil {
			return fmt.Errorf("bound the lock waits of project %s's raise: %w", key, err)
		}
		_, err := raiseVisibilityRevision(ctx, tx, key, above)
		return err
	})
}

const visibilityRevisionUpdate = `
	update project_visibility_states set visibility_revision = next_visibility_revision(visibility_revision, $2)
	where project_key = $1
	returning visibility_revision
`

func raiseVisibilityRevision(ctx context.Context, tx pgx.Tx, key string, above int64) (int64, error) {
	if err := lockProject(ctx, tx, key); err != nil {
		return 0, err
	}
	var revision int64
	err := tx.QueryRow(ctx, visibilityRevisionUpdate, key, above).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := ReadOwner(ctx, tx, key); err != nil {
			return 0, err
		}
		return 0, fmt.Errorf("%w: %s", ErrProjectVisibilityStateMissing, key)
	}
	if err != nil {
		return 0, fmt.Errorf("raise the visibility revision of project %s: %w", key, err)
	}
	return revision, nil
}

// WrittenAnswerAtServedRevision keeps an access write's answer at or above the highest revision
// served for its project. If the answer is below that floor, it raises the project's revision in
// tx and reads the answer again so it includes state changes committed after the original read.
// It neither commits tx nor records the answer as served; the caller records it only after commit.
func WrittenAnswerAtServedRevision(ctx context.Context, served *ServedRevisions, tx pgx.Tx, answer model.ProjectAccess) (model.ProjectAccess, error) {
	floor := served.Floor(answer.Project)
	if answer.VisibilityRevision >= floor {
		return answer, nil
	}
	if _, err := raiseVisibilityRevision(ctx, tx, answer.Project, floor); err != nil {
		return model.ProjectAccess{}, err
	}
	return readProject(ctx, tx, answer.Project)
}

// RaiseEveryVisibilityRevision raises every project's revision above its last value and the
// database's clock, each project in a transaction of its own under its owner lock, the projects
// that are not closing first and the closing ones last. PostgreSQL applies lockBound separately
// to each lock acquisition. The scan tries each project it waited out once more after the others
// and answers an error naming each project still held. A process runs it at its start because it
// remembers no revision it answered, and a restore may have left a row below one an earlier
// process answered. A project with no state row is logged and skipped, since its own reads answer
// that fault.
func RaiseEveryVisibilityRevision(ctx context.Context, pool *store.Pool, lockBound time.Duration) error {
	rows, err := pool.Query(ctx, `
		select p.key from projects p left join project_visibility_states s on s.project_key = p.key
		order by coalesce(s.closing, false), p.key
	`)
	if err != nil {
		return fmt.Errorf("read the projects to raise the visibility revision of: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the projects to raise the visibility revision of: %w", err)
	}
	var waitedOut []string
	for _, key := range keys {
		err := raiseOne(ctx, pool, key, lockBound)
		if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
			waitedOut = append(waitedOut, key)
			continue
		}
		if err != nil {
			return err
		}
	}
	var failed []error
	for _, key := range waitedOut {
		if err := raiseOne(ctx, pool, key, lockBound); err != nil {
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("raise the visibility revision of every project: %w", errors.Join(failed...))
	}
	return nil
}

func raiseOne(ctx context.Context, pool *store.Pool, key string, lockBound time.Duration) error {
	err := raiseWithin(ctx, pool, key, 0, lockBound)
	switch {
	case errors.Is(err, ErrProjectNotFound):
		return nil
	case errors.Is(err, ErrProjectVisibilityStateMissing):
		slog.Error("dispatch: a project has no visibility state row, so its visibility revision is not raised", "project", key, "error", err)
		return nil
	}
	return err
}

// ErrStartRaiseEnded is ServedRevisions.Ready's answer once the start raise ended before it raised
// every project, as at a process's stop: no answer it held waits for a raise that will not come.
var ErrStartRaiseEnded = errors.New("the start raise of every project's visibility revision ended before it raised every project")

// ErrRaisePending refuses a read or an access write while the start raise has not finished within
// its process-wide startup window. It also refuses a read whose row below the served floor was not
// repaired, because the read's deadline passed or because the repair failed.
var ErrRaisePending = errors.New("this process cannot yet serve the project's visibility revision; try again")

// ServedRevisions is one process's memory of the highest visibility revision it answered for each
// project it answered, and the outcome of its start raise: done (MarkReady) or ended unfinished
// (End), whichever comes first. An answer below what the process answered before would read as a
// visibility older than one a reader already holds, which a restore of the database can make the
// rows hold. A nil *ServedRevisions is ready and reads 0 for every project.
type ServedRevisions struct {
	settled    chan struct{}
	settleOnce sync.Once
	outcome    error
	wait       time.Duration
	startBy    time.Time
	mu         sync.Mutex
	highest    map[string]int64
}

// NewServedRevisions remembers no revision yet. Its startup window begins at construction, lasts
// wait and is shared by every Ready call. Each ReadAtServedRevision also has wait from its own
// start to finish a repair. The caller chooses wait as a constant, not as a deployment setting: it
// must stay below Cipher's shortest membership-read timeout, because Cipher takes a timeout of its
// own for an outage and serves an older kept answer.
func NewServedRevisions(wait time.Duration) *ServedRevisions {
	return &ServedRevisions{settled: make(chan struct{}), wait: wait, startBy: time.Now().Add(wait), highest: map[string]int64{}}
}

func (s *ServedRevisions) MarkReady() { s.settle(nil) }

func (s *ServedRevisions) End() { s.settle(ErrStartRaiseEnded) }

func (s *ServedRevisions) settle(outcome error) {
	if s == nil {
		return
	}
	s.settleOnce.Do(func() {
		s.outcome = outcome
		close(s.settled)
	})
}

// Ready answers once the start raise settled, with its outcome; ctx's error first; or
// ErrRaisePending once the startup window NewServedRevisions began has passed.
func (s *ServedRevisions) Ready(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-s.settled:
		return s.outcome
	default:
	}
	left := time.Until(s.startBy)
	if left <= 0 {
		return ErrRaisePending
	}
	bound := time.NewTimer(left)
	defer bound.Stop()
	var err error
	select {
	case <-s.settled:
		err = s.outcome
	case <-ctx.Done():
		return ctx.Err()
	case <-bound.C:
		err = ErrRaisePending
	}
	if ended := ctx.Err(); ended != nil {
		return ended
	}
	return err
}

func (s *ServedRevisions) Floor(key string) int64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.highest[key]
}

func (s *ServedRevisions) Served(key string, revision int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if revision > s.highest[key] {
		s.highest[key] = revision
	}
}

// ReadAtServedRevision answers read's answer for project key once served's start raise is done.
// A restore can leave the row below the highest revision this process already answered. The
// repair raises it and rereads on the same transaction, so another restore after commit cannot
// lower that answer. Only a committed answer is recorded as served.
//
// The repair's deadline is the configured wait after this call begins, so the wait for the start
// raise and the first read use it up too, and a repair with no time left is refused at once. It
// covers the repair from taking its connection through its commit. The first read runs on ctx
// alone and retains its errors, so a slow database stays an outage to the caller. Within the
// deadline, PostgreSQL ends the owner-lock statement and the row-update statement at half the wait
// each, since a cancel from the client alone can leave a statement in PostgreSQL's lock queue.
//
// A repair failure answers ErrRaisePending, except a missing project or the request's own end.
func ReadAtServedRevision[T any](ctx context.Context, served *ServedRevisions, pool *store.Pool, key string, revision func(T) int64, read func(context.Context, store.Queryer) (T, error)) (T, error) {
	var repairBy time.Time
	if served != nil {
		repairBy = time.Now().Add(served.wait)
	}
	var none T
	if err := served.Ready(ctx); err != nil {
		return none, err
	}
	answer, err := read(ctx, pool)
	if err != nil {
		return none, err
	}
	if floor := served.Floor(key); revision(answer) < floor {
		answer, err = repairBelowFloor(ctx, served, pool, key, floor, repairBy, read)
		if err != nil {
			return none, err
		}
	}
	served.Served(key, revision(answer))
	return answer, nil
}

func repairBelowFloor[T any](ctx context.Context, served *ServedRevisions, pool *store.Pool, key string, floor int64, repairBy time.Time, read func(context.Context, store.Queryer) (T, error)) (T, error) {
	repair, end := context.WithDeadline(ctx, repairBy)
	defer end()
	var none, answer T
	waitEnded := false
	err := pgx.BeginFunc(repair, pool, func(tx pgx.Tx) error {
		var previous string
		if err := tx.QueryRow(repair, `select current_setting('statement_timeout')`).Scan(&previous); err != nil {
			return err
		}
		if _, err := tx.Exec(repair, store.StatementTimeoutConfig(served.wait/2)); err != nil {
			return err
		}
		if _, err := raiseVisibilityRevision(repair, tx, key, floor); err != nil {
			state := store.ReadSQLState(err)
			waitEnded = state.Is(pgerrcode.LockNotAvailable) ||
				state.Is(pgerrcode.QueryCanceled) && strings.Contains(state.PgError().Message, "statement timeout")
			return err
		}
		if _, err := tx.Exec(repair, `select set_config('statement_timeout', $1, true)`, previous); err != nil {
			return err
		}
		var err error
		answer, err = read(repair, tx)
		return err
	})
	if err == nil {
		return answer, nil
	}
	if ended := ctx.Err(); ended != nil {
		return none, ended
	}
	if errors.Is(err, ErrProjectNotFound) {
		return none, err
	}
	expired := repair.Err()
	if !waitEnded && (expired == nil || !errors.Is(err, expired)) {
		slog.ErrorContext(ctx, "dispatch: repair a project's visibility revision", "project", key, "error", err)
	}
	return none, fmt.Errorf("%w: project %s: %w", ErrRaisePending, key, err)
}

func ClosingProjects(ctx context.Context, q store.Queryer) (count, oldestSeconds int64, err error) {
	err = q.QueryRow(ctx, `
		select count(*), coalesce(floor(extract(epoch from clock_timestamp() - min(closing_since))), 0)::bigint
		from project_visibility_states where closing
	`).Scan(&count, &oldestSeconds)
	if err != nil {
		return 0, 0, fmt.Errorf("read the closing projects: %w", err)
	}
	return count, oldestSeconds, nil
}
