package access

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

func raiseVisibilityRevision(ctx context.Context, tx pgx.Tx, key string, above int64) (int64, error) {
	if err := lockProject(ctx, tx, key); err != nil {
		return 0, err
	}
	var revision int64
	err := tx.QueryRow(ctx, `
		update project_visibility_states set visibility_revision = next_visibility_revision(visibility_revision, $2)
		where project_key = $1
		returning visibility_revision
	`, key, above).Scan(&revision)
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
// that are not closing first and the closing ones last. It waits at most lockBound for each
// project's lock, tries each project it waited out once more after the others, and answers an
// error that names each project still held then. A process runs it at its start because it
// remembers no revision it answered, and a restore may have left a row below one an earlier
// process answered; the bound lets a write that holds one project's lock hold up no other
// project's raise. A project with no state row is logged and skipped, since its own reads answer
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

// ErrRaisePending answers a request that waited its bound for a raise of a visibility revision:
// the start raise (ServedRevisions.Ready), or a read's raise of a row below the floor, which waits
// for the project's owner lock and its state row (ReadAtServedRevision). A request waits no longer
// than that, since a credential checked at its start, which can end during an unbounded wait, would
// otherwise be served past its end.
var ErrRaisePending = errors.New("this process has not raised the project's visibility revision within the request's wait; try again")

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
	mu         sync.Mutex
	highest    map[string]int64
}

// NewServedRevisions remembers no revision yet. Ready holds a request at most wait for the start
// raise, and ReadAtServedRevision's raise of a row below the floor waits at most wait for the
// project's locks.
func NewServedRevisions(wait time.Duration) *ServedRevisions {
	return &ServedRevisions{settled: make(chan struct{}), wait: wait, highest: map[string]int64{}}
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
// ErrRaisePending once the wait NewServedRevisions took has passed.
func (s *ServedRevisions) Ready(ctx context.Context) error {
	if s == nil {
		return nil
	}
	select {
	case <-s.settled:
		return s.outcome
	default:
	}
	bound := time.NewTimer(s.wait)
	defer bound.Stop()
	select {
	case <-s.settled:
		return s.outcome
	case <-ctx.Done():
		return ctx.Err()
	case <-bound.C:
		return ErrRaisePending
	}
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

// ReadAtServedRevision answers read's answer for project key once served's start raise is done
// (Ready, so ErrRaisePending past the request's wait), at a revision no lower than the highest this
// process answered for key: where read answers below it, it raises key's row above it in a
// transaction of its own and reads again. That raise waits for the project's owner lock and its
// state row no longer than the same wait, and answers ErrRaisePending past it. It records the answer
// as served. A restore can put a row below a revision a reader already holds, and an answer below it
// would read as a visibility older than one the reader has.
func ReadAtServedRevision[T any](ctx context.Context, served *ServedRevisions, pool *store.Pool, key string, revision func(T) int64, read func(context.Context) (T, error)) (T, error) {
	var none T
	if err := served.Ready(ctx); err != nil {
		return none, err
	}
	answer, err := read(ctx)
	if err != nil {
		return none, err
	}
	if floor := served.Floor(key); revision(answer) < floor {
		if err := raiseWithin(ctx, pool, key, floor, served.wait); err != nil {
			if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
				return none, fmt.Errorf("%w: project %s's owner lock or state row was held past it", ErrRaisePending, key)
			}
			return none, err
		}
		if answer, err = read(ctx); err != nil {
			return none, err
		}
	}
	served.Served(key, revision(answer))
	return answer, nil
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
