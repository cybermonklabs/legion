package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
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

// WrittenAnswerAtServedRevision raises a project's first answer in this process, or an answer below
// its served or committed-raised floor, in tx under the owner lock the caller already holds.
// It reads the answer again after raising, but neither commits nor records it. The caller records
// the answer with Served only after commit, so a rollback leaves no first-raise mark. Its failure
// is ErrRaisePending, which the caller must roll back, except a missing project or ctx's own end.
// It logs the cause of an ErrRaisePending, except an expired wait.
func WrittenAnswerAtServedRevision(ctx context.Context, served *ServedRevisions, tx pgx.Tx, answer model.ProjectAccess) (model.ProjectAccess, error) {
	floor := served.minimum(answer.Project)
	if served == nil || floor != 0 && answer.VisibilityRevision >= floor {
		return answer, nil
	}
	raised, err := raiseWrittenAnswer(ctx, tx, answer.Project, floor)
	if err != nil {
		refused := refusedBelowFloor(ctx, answer.Project, err)
		if errors.Is(refused, ErrRaisePending) && !timedOut(ctx, err) {
			slog.ErrorContext(ctx, "dispatch: raise a project's visibility revision in its access write", "project", answer.Project, "error", err)
		}
		return model.ProjectAccess{}, refused
	}
	return raised, nil
}

func raiseWrittenAnswer(ctx context.Context, tx pgx.Tx, key string, above int64) (model.ProjectAccess, error) {
	if _, err := raiseVisibilityRevision(ctx, tx, key, above); err != nil {
		return model.ProjectAccess{}, err
	}
	return readProject(ctx, tx, key)
}

// BoundVisibilityRaise has PostgreSQL end tx's session once it has been idle in the transaction for
// a second, so a process lost with its connection still open frees its locks. A transaction that
// can raise a project's visibility revision calls it before it takes the project's owner lock.
func BoundVisibilityRaise(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `set local idle_in_transaction_session_timeout = '1s'`); err != nil {
		return fmt.Errorf("bound the idle time of a visibility revision's raise: %w", err)
	}
	return nil
}

// RaiseEveryVisibilityRevision gives every project the committed raise that its first answer in
// this process needs, each project in a transaction of its own under its owner lock, the closing
// ones last. PostgreSQL applies lockBound separately to each lock acquisition. The pass returns at
// ctx's end, also while it waits for a raise that a read started, which goes on without it. A
// process runs the pass at its start, in the background: a restore may have left a row below a
// revision an earlier process answered.
//
// It shares each project's raise with the reads that wait for one, so a project takes one
// connection, and it raises no project again that a read already raised. No other project's answer
// waits for it, and it records none as served. A project whose lock it waited out, whose shared
// raise failed under a read's shorter limits or whose raise panicked is tried once more after the
// others, and the error names each project that failed again. A project with no state row is logged
// and skipped, since its own reads answer that fault.
func (s *ServedRevisions) RaiseEveryVisibilityRevision(ctx context.Context, pool *store.Pool, lockBound time.Duration) error {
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
	var again []string
	for _, key := range keys {
		err := s.raiseInPass(ctx, pool, key, lockBound)
		if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) || errors.Is(err, errReadsRaiseFailed) || errors.Is(err, errRaisePanicked) {
			again = append(again, key)
			continue
		}
		if err != nil {
			return err
		}
	}
	var failed []error
	for _, key := range again {
		if err := s.raiseInPass(ctx, pool, key, lockBound); err != nil {
			failed = append(failed, err)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("raise the visibility revision of every project: %w", errors.Join(failed...))
	}
	return nil
}

var (
	errReadsRaiseFailed = errors.New("the raise a read started failed")
	errRaisePanicked    = errors.New("the raise panicked")
	errRaiseSlotWait    = errors.New("no other project's raise ended in time")
)

const raiseSlots = 25

func (s *ServedRevisions) raiseInPass(ctx context.Context, pool *store.Pool, key string, lockBound time.Duration) error {
	led := false
	err := s.awaitShared(ctx, key, func() error {
		led = true
		return s.raise(ctx, ctx, pool, key, lockTimeoutConfig(lockBound))
	})
	if ended := ctx.Err(); ended != nil {
		return ended
	}
	switch {
	case errors.Is(err, ErrProjectNotFound):
		return nil
	case errors.Is(err, ErrProjectVisibilityStateMissing):
		slog.Error("dispatch: a project has no visibility state row, so its visibility revision is not raised", "project", key, "error", err)
		return nil
	case err != nil && !led:
		return fmt.Errorf("%w: project %s: %w", errReadsRaiseFailed, key, err)
	}
	return err
}

// ErrRaisePending refuses an answer whose project's first raise or restore repair did not
// succeed, or whose bounded wait or reread ended before it could answer a current revision.
var ErrRaisePending = errors.New("this process cannot yet serve the project's visibility revision; try again")

// ServedRevisions is one process's memory of each project's visibility revisions: the highest it
// answered, which Floor reads, and the highest a committed raise of its own gave the row, even one
// it answered nothing for. A project with neither has had no raise here, and its first answer needs
// one. A row below either is one a restore of the database put back, also a restore between a raise
// and the first answer. The raises of one project are shared, so they take one connection however
// many callers wait, and a process raises at most raiseSlots projects at once, so locked projects
// leave the rest of the shared pool to other requests. A nil *ServedRevisions records nothing and
// leaves every answer as it is.
type ServedRevisions struct {
	slots     chan struct{}
	wait      time.Duration
	mu        sync.Mutex
	projects  map[string]projectRevisions
	repairs   singleflight.Group
	repairing duty.Work
}

type projectRevisions struct {
	served, raised int64
}

// NewServedRevisions gives each visibility read wait from its request's arrival for shared raises
// and rereads. The caller chooses a constant below Cipher's shortest membership-read timeout:
// Cipher treats its own timeout as an outage and may serve an older kept answer.
func NewServedRevisions(wait time.Duration) *ServedRevisions {
	return &ServedRevisions{wait: wait, slots: make(chan struct{}, raiseSlots), projects: map[string]projectRevisions{}}
}

func (s *ServedRevisions) minimum(key string) int64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.projects[key]
	return max(state.served, state.raised)
}

func (s *ServedRevisions) raised(key string, revision int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.projects[key]
	state.raised = max(state.raised, revision)
	s.projects[key] = state
}

func (s *ServedRevisions) accept(key string, revision int64) (int64, bool) {
	if s == nil {
		return 0, true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.projects[key]
	floor := max(state.served, state.raised)
	if floor == 0 || revision < floor {
		return floor, false
	}
	state.served = max(state.served, revision)
	s.projects[key] = state
	return floor, true
}

func (s *ServedRevisions) Floor(key string) int64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.projects[key].served
}

func (s *ServedRevisions) Served(key string, revision int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := s.projects[key]
	state.served = max(state.served, revision)
	s.projects[key] = state
}

var errRepairsStopped = errors.New("this process is stopping and starts no repair")

// WaitRepairs returns once every raise a read or the start pass began has ended, and none starts
// from its call on. A read's raise outlives the requests that wait for it, so a process calls this
// before it closes the pool the raises run on.
func (s *ServedRevisions) WaitRepairs() {
	if s == nil {
		return
	}
	s.repairing.Close()
}

func (s *ServedRevisions) awaitRepair(ctx context.Context, pool *store.Pool, key string) error {
	return s.awaitShared(ctx, key, func() error { return s.repair(pool, key) })
}

func (s *ServedRevisions) awaitShared(ctx context.Context, key string, raise func() error) error {
	raised := s.repairs.DoChan(key, func() (_ any, err error) {
		defer func() {
			if recovered := recover(); recovered != nil {
				slog.Error("dispatch: a raise of a project's visibility revision panicked", "project", key, "panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
				err = fmt.Errorf("%w: project %s: %v", errRaisePanicked, key, recovered)
			}
		}()
		return nil, raise()
	})
	select {
	case result := <-raised:
		if result.Err != nil {
			return result.Err
		}
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *ServedRevisions) repair(pool *store.Pool, key string) error {
	ctx, end := context.WithTimeout(context.Background(), 2*s.wait)
	defer end()
	slotWait, endSlotWait := context.WithTimeout(ctx, s.wait)
	defer endSlotWait()
	err := s.raise(ctx, slotWait, pool, key, lockTimeoutConfig(s.wait/2), store.StatementTimeoutConfig(s.wait/2))
	if err != nil && !errors.Is(err, errRepairsStopped) && !errors.Is(err, ErrProjectNotFound) && !timedOut(ctx, err) {
		slog.ErrorContext(ctx, "dispatch: repair a project's visibility revision", "project", key, "error", err)
	}
	return err
}

func lockTimeoutConfig(bound time.Duration) string {
	return fmt.Sprintf(`select set_config('lock_timeout', '%dms', true)`, max(bound.Milliseconds(), 1))
}

func (s *ServedRevisions) raise(ctx, slotWait context.Context, pool *store.Pool, key string, waitBounds ...string) error {
	if !s.repairing.Begin(1) {
		return errRepairsStopped
	}
	defer s.repairing.Done()
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	case <-slotWait.Done():
		return fmt.Errorf("%w: project %s: %w", errRaiseSlotWait, key, slotWait.Err())
	}
	var held int64
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := BoundVisibilityRaise(ctx, tx); err != nil {
			return err
		}
		for _, bound := range waitBounds {
			if _, err := tx.Exec(ctx, bound); err != nil {
				return fmt.Errorf("bound the waits of project %s's raise: %w", key, err)
			}
		}
		if err := lockProject(ctx, tx, key); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `select visibility_revision from project_visibility_states where project_key = $1`, key).Scan(&held)
		if errors.Is(err, pgx.ErrNoRows) {
			return missingVisibilityState(ctx, tx, key)
		}
		if err != nil {
			return fmt.Errorf("read the visibility revision of project %s: %w", key, err)
		}
		if floor := s.minimum(key); floor == 0 || held < floor {
			held, err = raiseLockedVisibilityRevision(ctx, tx, key, floor)
		}
		return err
	})
	if err != nil {
		return err
	}
	s.raised(key, held)
	return nil
}

func timedOut(ctx context.Context, err error) bool {
	state, ended := store.ReadSQLState(err), ctx.Err()
	return errors.Is(err, errRaiseSlotWait) || state.Is(pgerrcode.LockNotAvailable) ||
		state.Is(pgerrcode.QueryCanceled) && strings.Contains(state.PgError().Message, "statement timeout") ||
		ended != nil && errors.Is(err, ended)
}

// ReadAtServedRevision answers read's answer for project key once a raise of the project committed
// in this process, and never below the highest revision the process answered or raised for it.
// started is when the request arrived, before any wait of the caller's own.
//
// The first read runs on ctx alone and retains its errors, so a slow database stays an outage to
// the caller. Everything after it ends at the configured wait after started, and its failures answer
// ErrRaisePending, except a missing project or the request's own end. A read that answers after
// that deadline is refused too.
//
// The floor from before a read tells a row that a restore put back, which needs a raise, from an
// answer that a write or a raise outran, which needs only another read. Each later read is compared
// again as its answer is recorded, since another restore can follow the raise's commit.
//
// The raise belongs to the project, not to a read: one runs at a time, no request's end cancels
// it, and the reads that wait for it hold no connection, so a locked project takes one connection
// of the pool however many reads ask for it. It raises only a project this process has not raised
// or a row still below the floor, since a read of the old row can ask after another already raised
// it. A failed raise refuses every read that waits for it, since on a locked project each further
// try would cost another read and end in the same refusal.
//
// PostgreSQL ends each waiting statement of a raise that a read started at half the wait, since a
// cancel from the client closes the connection and can leave the statement in PostgreSQL's lock
// queue. The wait for the project's lock has a lock_timeout of its own, since store.LockOwner lifts
// a statement_timeout equal to the session's default. That raise's own limit is twice the wait, and
// its wait for a slot (raiseSlots) ends at half of that, which leaves both statements their time. A
// raise the start pass began keeps the pass's limits, and a read that joins it still leaves at the
// read's own deadline.
func ReadAtServedRevision[T any](ctx context.Context, served *ServedRevisions, pool *store.Pool, key string, started time.Time, revision func(T) int64, read func(context.Context, store.Queryer) (T, error)) (T, error) {
	var none T
	before := served.minimum(key)
	answer, err := read(ctx, pool)
	if err != nil {
		return none, err
	}
	floor, accepted := served.accept(key, revision(answer))
	if accepted {
		return answer, nil
	}
	bounded, end := context.WithDeadline(ctx, started.Add(served.wait))
	defer end()
	if err := bounded.Err(); err != nil {
		return none, refusedBelowFloor(ctx, key, err)
	}
	for !accepted {
		if floor == 0 || revision(answer) < before {
			if err := served.awaitRepair(bounded, pool, key); err != nil {
				return none, refusedBelowFloor(ctx, key, err)
			}
		}
		before = served.minimum(key)
		answer, err = read(bounded, pool)
		if err == nil {
			err = bounded.Err()
		}
		if err != nil {
			refused := refusedBelowFloor(ctx, key, err)
			if errors.Is(refused, ErrRaisePending) && !timedOut(bounded, err) {
				slog.ErrorContext(ctx, "dispatch: read a project again below its served visibility revision", "project", key, "error", err)
			}
			return none, refused
		}
		floor, accepted = served.accept(key, revision(answer))
	}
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

// The names on /metrics of what ClosingProjects reads.
const (
	ClosingProjectsGauge              = "envoy_dispatch_projects_closing"
	ClosingProjectsOldestSecondsGauge = "envoy_dispatch_projects_closing_oldest_seconds"
)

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
