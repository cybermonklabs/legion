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

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// RaiseVisibilityRevision raises project key's visibility revision above its last value, above
// above and above the database clock (next_visibility_revision), and answers the revision it
// wrote. It takes the project's owner lock first and then the state row, the order every writer of
// a project takes (store.LockOwner). A key no project holds is ErrProjectNotFound, and a project
// with no state row ErrProjectVisibilityStateMissing.
func RaiseVisibilityRevision(ctx context.Context, tx pgx.Tx, key string, above int64) (int64, error) {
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

// RaiseEveryVisibilityRevision raises the visibility revision of every project, each in a
// transaction of its own whose wait for the project's owner lock ends at lockBound, so a write
// that holds one project's lock holds up no other project's raise. A project whose wait ran out is
// tried once more after the others, and the call answers an error naming each project whose second
// try failed too. A project deleted meanwhile is skipped, and so is one with no state row, after a
// line at ERROR: its own reads answer that fault already.
func RaiseEveryVisibilityRevision(ctx context.Context, pool *store.Pool, lockBound time.Duration) error {
	rows, err := pool.Query(ctx, `select key from projects order by key`)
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

// raiseOne raises project key's visibility revision in a transaction of its own whose lock waits
// end at lockBound. A project that is gone, or has no state row, answers nil.
func raiseOne(ctx context.Context, pool *store.Pool, key string, lockBound time.Duration) error {
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", lockBound.Milliseconds())); err != nil {
			return fmt.Errorf("bound the lock waits of project %s's raise: %w", key, err)
		}
		_, err := RaiseVisibilityRevision(ctx, tx, key, 0)
		return err
	})
	switch {
	case errors.Is(err, ErrProjectNotFound):
		return nil
	case errors.Is(err, ErrProjectVisibilityStateMissing):
		slog.Error("dispatch: a project has no visibility state row, so its visibility revision is not raised", "project", key, "error", err)
		return nil
	}
	return err
}

// ServedRevisions is one process's memory of the highest visibility revision it answered for each
// project it answered, and whether its start raise is done (MarkReady). An answer below what the
// process answered before would read as a visibility older than one a reader already holds, which
// a restore of the database can make the rows hold. A nil *ServedRevisions is ready and reads 0
// for every project.
type ServedRevisions struct {
	ready     chan struct{}
	readyOnce sync.Once
	mu        sync.Mutex
	highest   map[string]int64
}

// NewServedRevisions answers a ServedRevisions that has answered nothing and is not ready.
func NewServedRevisions() *ServedRevisions {
	return &ServedRevisions{ready: make(chan struct{}), highest: map[string]int64{}}
}

// MarkReady records that the start raise is done, which releases every Await.
func (s *ServedRevisions) MarkReady() {
	if s == nil {
		return
	}
	s.readyOnce.Do(func() { close(s.ready) })
}

// Await returns once MarkReady has run, or ctx's error when ctx ends first.
func (s *ServedRevisions) Await(ctx context.Context) error {
	if s == nil {
		return nil
	}
	select {
	case <-s.ready:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Floor is the highest revision the process answered for project key, 0 for none.
func (s *ServedRevisions) Floor(key string) int64 {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.highest[key]
}

// Served records that the process answered revision for project key; it keeps the highest.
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

// ReadAtServedRevision answers read's answer for project key, never at a revision below the
// highest served answered for it. It waits for served to be ready, reads, and where the answer's
// revision is below that floor raises the project's revision above it, in a transaction of its own
// (RaiseVisibilityRevision), and reads once more; it then records the revision it answers.
func ReadAtServedRevision[T any](ctx context.Context, served *ServedRevisions, pool *store.Pool, key string, revision func(T) int64, read func(context.Context) (T, error)) (T, error) {
	var none T
	if err := served.Await(ctx); err != nil {
		return none, err
	}
	answer, err := read(ctx)
	if err != nil {
		return none, err
	}
	if floor := served.Floor(key); revision(answer) < floor {
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			_, err := RaiseVisibilityRevision(ctx, tx, key, floor)
			return err
		}); err != nil {
			return none, err
		}
		if answer, err = read(ctx); err != nil {
			return none, err
		}
	}
	served.Served(key, revision(answer))
	return answer, nil
}

// ClosingProjects answers how many projects are closing, and how long, in whole seconds, the one
// closing longest has been, 0 for none.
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
