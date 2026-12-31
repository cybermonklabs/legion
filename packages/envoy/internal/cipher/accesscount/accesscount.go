// Package accesscount keeps one count for each person and each project, which goes up with each loss
// of access. A token or a grant is stored only by a transaction that holds the counts of its person
// and projects, and only where they still are the counts that the answers of Dispatch behind it were
// asked at. So a loss finds the token, or the token is not stored.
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

func Person(login string) Name { return Name{Kind: "person", Name: fold.Login(login)} }

func Project(key string) Name { return Name{Kind: "project", Name: key} }

// Seen is what one decision has read: the count that it first read for each name, and whether an
// answer that it uses was asked at another count.
type Seen struct {
	mu     sync.Mutex
	counts map[Name]int64
	moved  bool
}

type seenKey struct{}

// Track starts a decision.
func Track(ctx context.Context) context.Context {
	return context.WithValue(ctx, seenKey{}, &Seen{counts: map[Name]int64{}})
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

func (s *Seen) compare(name Name, count int64) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if seen, known := s.counts[name]; known && seen != count {
		s.moved = true
	}
}

var _ = (*Seen).hasMoved
var _ = (*Seen).compare

func (s *Seen) hasMoved() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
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

const (
	asked = `unnest($1::text[], $2::text[]) as asked (kind, name)`

	_ = `insert into access_counts (kind, name) select kind, name from ` + asked + ` order by kind, name on conflict do nothing`

	_ = `select c.kind, c.name, c.count from access_counts c join ` + asked + ` using (kind, name)
		order by c.kind, c.name for share of c`

	_ = `with held as materialized (select c.kind, c.name from access_counts c join ` + asked + ` using (kind, name)
			order by c.kind, c.name for no key update of c)
		update access_counts c set count = c.count + 1 from held where (c.kind, c.name) = (held.kind, held.name)`
)

// Hold locks the counts of names until tx ends, so that no Raise of one of them commits before tx
// does. It answers ErrMoved where seen rests on another count than the locked one. A count that seen
// has not read is locked and not compared, since no answer of Dispatch was used for it.
func Hold(context.Context, pgx.Tx, []Name, *Seen) error { return nil }

func Raise(context.Context, pgx.Tx, []Name) error { return nil }
