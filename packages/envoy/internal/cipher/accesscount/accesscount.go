// Package accesscount keeps one count for each person and each project, which goes up with each loss
// of access. A token or a grant is stored only by a transaction that shares the locks of its person
// and projects (Share), and only where their counts still are the ones at which Dispatch was asked
// about them (Seen.Moved). So a loss, which takes the locks alone (Raise), finds the token, or the
// token is not stored.
package accesscount

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/fold"
)

// ErrMoved means that access was lost while a decision was made. The decision has to be made again.
var ErrMoved = errors.New("accesscount: access was lost while this was decided")

type Name struct{ Kind, Name string }

// Counts is the count of each of some names.
type Counts map[Name]int64

func Person(login string) Name { return Name{Kind: "person", Name: fold.Login(login)} }

func Project(key string) Name { return Name{Kind: "project", Name: key} }

// Seen is what one decision has read: the count that it first read for each name, and whether an
// answer that it uses was asked at another count.
type Seen struct {
	mu     sync.Mutex
	counts Counts
	moved  bool
}

type seenKey struct{}

// Track starts a decision.
func Track(ctx context.Context) context.Context {
	return context.WithValue(ctx, seenKey{}, &Seen{counts: Counts{}})
}

// From is the decision of ctx, nil outside one.
func From(ctx context.Context) *Seen {
	seen, _ := ctx.Value(seenKey{}).(*Seen)
	return seen
}

// Count is the count that the decision first read for name. The first call reads it.
func (s *Seen) Count(name Name, read func() (int64, error)) (int64, error) {
	s.mu.Lock()
	count, known := s.counts[name]
	s.mu.Unlock()
	if known {
		return count, nil
	}
	count, err := read()
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if first, known := s.counts[name]; known {
		return first, nil
	}
	s.counts[name] = count
	return count, nil
}

// Move marks the decision as resting on an answer that was asked at another count.
func (s *Seen) Move() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.moved = true
}

// Moved reports whether the decision is marked, or read another count of a name than now has. A name
// that the decision did not read counts for nothing, since no answer of Dispatch was used for it.
// Outside a decision, where s is nil, nothing has moved.
func (s *Seen) Moved(now Counts) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, count := range now {
		if seen, known := s.counts[name]; known && seen != count {
			return true
		}
	}
	return s.moved
}

type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Read answers 0 for a name that has no row.
func Read(ctx context.Context, q Queryer, name Name) (int64, error) {
	var count int64
	err := q.QueryRow(ctx, `select count from access_counts where kind = $1 and name = $2`, name.Kind, name.Name).Scan(&count)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("accesscount: read the count of the %s: %w", name.Kind, err)
	}
	return count, nil
}

const asked = `unnest($1::text[], $2::text[]) as asked (kind, name)`

// lockNames takes one lock for each name, in the order of the keys, so that two transactions that
// name the same names never wait for each other. It is no lock of a row: PostgreSQL lets a new
// share lock join one that stands on a row, past a writer that waits, so that overlapping trades of
// one project could keep its loss out for ever. Behind a waiting advisory lock, new ones queue.
func lockNames(lock string) string {
	return `select ` + lock + `(key) from (
		select hashtextextended('access ' || kind || ' ' || name, 0) as key from ` + asked + ` order by key) keys`
}

// Share keeps each Raise of names waiting until tx ends, and answers their counts.
func Share(ctx context.Context, tx pgx.Tx, names []Name) (Counts, error) {
	counts := Counts{}
	if len(names) == 0 {
		return counts, nil
	}
	err := underLocks(ctx, tx, `pg_advisory_xact_lock_shared`, names, `select asked.kind, asked.name, coalesce(c.count, 0)
		from `+asked+` left join access_counts c using (kind, name)`, func(rows pgx.Rows) error {
		var name Name
		var count int64
		_, err := pgx.ForEachRow(rows, []any{&name.Kind, &name.Name, &count}, func() error {
			counts[name] = count
			return nil
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("accesscount: share the counts: %w", err)
	}
	return counts, nil
}

// Raise waits for each transaction that shares one of names, and adds one to the count of each.
func Raise(ctx context.Context, tx pgx.Tx, names []Name) error {
	if len(names) == 0 {
		return nil
	}
	err := underLocks(ctx, tx, `pg_advisory_xact_lock`, names, `insert into access_counts as c (kind, name, count)
		select distinct kind, name, 1 from `+asked+` on conflict (kind, name) do update set count = c.count + 1`, func(rows pgx.Rows) error {
		rows.Close()
		return rows.Err()
	})
	if err != nil {
		return fmt.Errorf("accesscount: raise the counts: %w", err)
	}
	return nil
}

// underLocks runs statement after the locks are taken, in a statement of its own, whose snapshot then
// holds each commit that the locks waited for.
func underLocks(ctx context.Context, tx pgx.Tx, lock string, names []Name, statement string, read func(pgx.Rows) error) error {
	kinds, keys := make([]string, len(names)), make([]string, len(names))
	for i, name := range names {
		kinds[i], keys[i] = name.Kind, name.Name
	}
	batch := &pgx.Batch{}
	batch.Queue(lockNames(lock), kinds, keys)
	batch.Queue(statement, kinds, keys).Query(read)
	return tx.SendBatch(ctx, batch).Close()
}
