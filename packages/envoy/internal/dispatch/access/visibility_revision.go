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
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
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
	return raiseLockedVisibilityRevision(ctx, tx, key, above)
}

func raiseLockedVisibilityRevision(ctx context.Context, tx pgx.Tx, key string, above int64) (int64, error) {
	var revision int64
	err := tx.QueryRow(ctx, visibilityRevisionUpdate, key, above).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, missingVisibilityState(ctx, tx, key)
	}
	if err != nil {
		return 0, fmt.Errorf("raise the visibility revision of project %s: %w", key, err)
	}
	return revision, nil
}

func missingVisibilityState(ctx context.Context, tx pgx.Tx, key string) error {
	if _, err := ReadOwner(ctx, tx, key); err != nil {
		return err
	}
	return fmt.Errorf("%w: %s", ErrProjectVisibilityStateMissing, key)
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
// its process-wide startup window. It also refuses a read whose answer stayed below the served
// floor, because the read's deadline passed, or because the project's repair or a later read failed.
var ErrRaisePending = errors.New("this process cannot yet serve the project's visibility revision; try again")

// ServedRevisions is one process's memory of the highest visibility revision it answered for each
// project it answered, the outcome of its start raise: done (MarkReady) or ended unfinished (End),
// whichever comes first, and the repairs its reads share. An answer below what the process answered
// before would read as a visibility older than one a reader already holds, which a restore of the
// database can make the rows hold. A nil *ServedRevisions is ready and reads 0 for every project.
type ServedRevisions struct {
	settled    chan struct{}
	settleOnce sync.Once
	outcome    error
	wait       time.Duration
	startBy    time.Time
	mu         sync.Mutex
	highest    map[string]int64
	repairs    singleflight.Group
	repairing  duty.Work
}

// NewServedRevisions remembers no revision yet. Its startup window begins at construction, lasts
// wait and is shared by every Ready call. Each ReadAtServedRevision also has wait, counted from its
// request's arrival, to answer at or above the served floor. The caller chooses wait as a constant,
// not as a deployment setting: it must stay below Cipher's shortest membership-read timeout,
// because Cipher takes a timeout of its own for an outage and serves an older kept answer.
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

var errRepairsStopped = errors.New("this process is stopping and starts no repair")

// WaitRepairs returns once every repair a read started has ended, and none starts from its call on.
// A repair outlives the requests that wait for it, so a process calls this before it closes the
// pool the repairs run on.
func (s *ServedRevisions) WaitRepairs() {
	if s == nil {
		return
	}
	s.repairing.Close()
}

func (s *ServedRevisions) awaitRepair(ctx context.Context, pool *store.Pool, key string) error {
	repaired := s.repairs.DoChan(key, func() (any, error) { return nil, s.repair(pool, key) })
	select {
	case result := <-repaired:
		if result.Err != nil {
			return result.Err
		}
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *ServedRevisions) repair(pool *store.Pool, key string) error {
	if !s.repairing.Begin(1) {
		return errRepairsStopped
	}
	defer s.repairing.Done()
	ctx, end := context.WithTimeout(context.Background(), 2*s.wait)
	defer end()
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, store.StatementTimeoutConfig(s.wait/2)); err != nil {
			return err
		}
		if err := lockProject(ctx, tx, key); err != nil {
			return err
		}
		var held int64
		err := tx.QueryRow(ctx, `select visibility_revision from project_visibility_states where project_key = $1`, key).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return missingVisibilityState(ctx, tx, key)
		}
		if err != nil {
			return fmt.Errorf("read the visibility revision of project %s: %w", key, err)
		}
		if floor := s.Floor(key); held < floor {
			_, err = raiseLockedVisibilityRevision(ctx, tx, key, floor)
		}
		return err
	})
	if err != nil && !errors.Is(err, ErrProjectNotFound) && !timedOut(ctx, err) {
		slog.ErrorContext(ctx, "dispatch: repair a project's visibility revision", "project", key, "error", err)
	}
	return err
}

func timedOut(ctx context.Context, err error) bool {
	state, ended := store.ReadSQLState(err), ctx.Err()
	return state.Is(pgerrcode.LockNotAvailable) ||
		state.Is(pgerrcode.QueryCanceled) && strings.Contains(state.PgError().Message, "statement timeout") ||
		ended != nil && errors.Is(err, ended)
}

// ReadAtServedRevision answers read's answer for project key once served's start raise is done,
// never below the highest revision this process already served for the project. started is when the
// request arrived, before any wait of the caller's own.
//
// The first read runs on ctx alone and retains its errors, so a slow database stays an outage to
// the caller. Everything after it ends at the configured wait after started, and its failures answer
// ErrRaisePending, except a missing project or the request's own end.
//
// The floor from before a read tells a row that a restore put back, which needs a repair, from an
// answer that a visibility write outran, which needs only another read. A read after a repair is
// compared again, since another restore can follow the repair's commit.
//
// The repair belongs to the project, not to a read: one runs at a time, no request's end cancels
// it, and the reads that wait for it hold no connection, so a locked project takes one connection
// of the pool however many reads ask for it. It raises only a row that is still below the floor,
// since a read of the old row can ask for a repair after another already raised it. A failed repair
// refuses every read that waits for it, since on a locked project each further try would cost
// another read and end in the same refusal.
//
// PostgreSQL ends each of the repair's waiting statements at half the wait, since a cancel from the
// client closes the connection and can leave the statement in PostgreSQL's lock queue. The repair's
// own limit, twice the wait, leaves both statements their time after a wait for a connection.
func ReadAtServedRevision[T any](ctx context.Context, served *ServedRevisions, pool *store.Pool, key string, started time.Time, revision func(T) int64, read func(context.Context, store.Queryer) (T, error)) (T, error) {
	var none T
	if err := served.Ready(ctx); err != nil {
		return none, err
	}
	before := served.Floor(key)
	answer, err := read(ctx, pool)
	if err != nil {
		return none, err
	}
	after := served.Floor(key)
	if revision(answer) >= after {
		served.Served(key, revision(answer))
		return answer, nil
	}
	bounded, end := context.WithDeadline(ctx, started.Add(served.wait))
	defer end()
	for revision(answer) < after {
		if err := bounded.Err(); err != nil {
			return none, refusedBelowFloor(ctx, key, err)
		}
		if revision(answer) < before {
			if err := served.awaitRepair(bounded, pool, key); err != nil {
				return none, refusedBelowFloor(ctx, key, err)
			}
		}
		before = served.Floor(key)
		answer, err = read(bounded, pool)
		if err != nil {
			refused := refusedBelowFloor(ctx, key, err)
			if errors.Is(refused, ErrRaisePending) && !timedOut(bounded, err) {
				slog.ErrorContext(ctx, "dispatch: read a project again below its served visibility revision", "project", key, "error", err)
			}
			return none, refused
		}
		after = served.Floor(key)
	}
	served.Served(key, revision(answer))
	return answer, nil
}

func refusedBelowFloor(ctx context.Context, key string, err error) error {
	if ended := ctx.Err(); ended != nil {
		return ended
	}
	if errors.Is(err, ErrProjectNotFound) {
		return err
	}
	return fmt.Errorf("%w: project %s: %w", ErrRaisePending, key, err)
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
