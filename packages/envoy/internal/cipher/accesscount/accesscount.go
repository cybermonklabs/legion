// Package accesscount keeps one count for each person and each project, which goes up with each loss
// of access. A token or a grant is stored only by a transaction that shares the locks of its person,
// of the person it is held for and of its projects (Share), and only where their counts still are the
// ones at which Dispatch was asked about them (Seen.Moved). So a loss, which takes the locks alone
// (Raise), finds the token, or the token is not stored.
package accesscount

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/fold"
)

// ErrMoved means that access was lost while a decision was made. The decision has to be made again.
var ErrMoved = errors.New("accesscount: access was lost while this was decided")

// ErrUnread means that a decision could not read a count, so nothing can tell it of a loss.
var ErrUnread = errors.New("accesscount: how often access was lost could not be read")

type Name struct{ Kind, Name string }

// Counts is the count of each of some names.
type Counts map[Name]int64

func Person(login string) Name { return Name{Kind: "person", Name: fold.Login(login)} }

func Project(key string) Name { return Name{Kind: "project", Name: key} }

// AgentToken is an agent token of Dispatch's, by its id. Its count goes up once, as it is revoked.
func AgentToken(id string) Name { return Name{Kind: "agent_token", Name: id} }

// Question is what Dispatch's answer about project rests on: the losses of project and, where the
// question names a person, of person.
func Question(project, person string) []Name {
	if person == "" {
		return []Name{Project(project)}
	}
	return []Name{Project(project), Person(person)}
}

// Seen is what one decision has read: the count that it first read for each name, whether an answer
// that it uses was asked at another count, and the error of a read that failed.
type Seen struct {
	mu       sync.Mutex
	counts   Counts
	expected []Name
	moved    bool
	unread   error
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

// Expect has the next read of a count also read those of names, which the decision will need. So a
// decision reads all its counts in one go. Outside a decision, where s is nil, it does nothing.
func (s *Seen) Expect(names ...Name) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expected = append(s.expected, names...)
}

// Counts are the counts of names as the decision first read them. Those that it has not read yet it
// reads with read. Once a read has failed, it answers that error and reads no more (Unread).
func (s *Seen) Counts(names []Name, read func([]Name) (Counts, error)) (Counts, error) {
	s.mu.Lock()
	if s.unread != nil {
		defer s.mu.Unlock()
		return nil, s.unread
	}
	unread := func(name Name) bool { _, known := s.counts[name]; return !known }
	var missing []Name
	if slices.ContainsFunc(names, unread) {
		for _, name := range slices.Concat(names, s.expected) {
			if unread(name) && !slices.Contains(missing, name) {
				missing = append(missing, name)
			}
		}
	}
	s.mu.Unlock()
	var now Counts
	if len(missing) > 0 {
		var err error
		if now, err = read(missing); err != nil {
			return nil, s.fail(err)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, count := range now {
		if unread(name) {
			s.counts[name] = count
		}
	}
	counts := Counts{}
	for _, name := range names {
		counts[name] = s.counts[name]
	}
	return counts, nil
}

func (s *Seen) fail(err error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unread == nil {
		s.unread = fmt.Errorf("%w: %w", ErrUnread, err)
	}
	return s.unread
}

// Unread is the error of the decision's read that failed, an ErrUnread, and nil where none did. Such a
// decision can store nothing, so it ends without another question. Outside a decision, where s is nil,
// it is nil.
func (s *Seen) Unread() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unread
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
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

const (
	asked = `unnest($1::text[], $2::text[]) as asked (kind, name)`

	readCounts = `select asked.kind, asked.name, coalesce(c.count, 0) from ` + asked + ` left join access_counts c using (kind, name)`
)

// Read answers the count of each of names, 0 for one that has no row.
func Read(ctx context.Context, q Queryer, names ...Name) (Counts, error) {
	kinds, keys := columns(names)
	rows, err := q.Query(ctx, readCounts, kinds, keys)
	if err != nil {
		return nil, fmt.Errorf("accesscount: read the counts: %w", err)
	}
	counts, err := collect(rows)
	if err != nil {
		return nil, fmt.Errorf("accesscount: read the counts: %w", err)
	}
	return counts, nil
}

func columns(names []Name) (kinds, keys []string) {
	kinds, keys = make([]string, len(names)), make([]string, len(names))
	for i, name := range names {
		kinds[i], keys[i] = name.Kind, name.Name
	}
	return kinds, keys
}

func collect(rows pgx.Rows) (Counts, error) {
	counts := Counts{}
	var name Name
	var count int64
	_, err := pgx.ForEachRow(rows, []any{&name.Kind, &name.Name, &count}, func() error {
		counts[name] = count
		return nil
	})
	return counts, err
}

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
	if len(names) == 0 {
		return Counts{}, nil
	}
	var counts Counts
	err := underLocks(ctx, tx, `pg_advisory_xact_lock_shared`, names, readCounts, func(rows pgx.Rows) (err error) {
		counts, err = collect(rows)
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

// endIdle ends the transaction of a copy of the broker that stops while it holds the locks, which would
// else keep every loss or every trade of their names waiting. A shorter limit of the session stays.
const endIdle = `select set_config('idle_in_transaction_session_timeout', '5s', true)
	where current_setting('idle_in_transaction_session_timeout')::interval not between '1 millisecond' and '5 seconds'`

// underLocks runs statement after the locks are taken, in a statement of its own, whose snapshot then
// holds each commit that the locks waited for.
func underLocks(ctx context.Context, tx pgx.Tx, lock string, names []Name, statement string, read func(pgx.Rows) error) error {
	kinds, keys := columns(names)
	batch := &pgx.Batch{}
	batch.Queue(endIdle)
	batch.Queue(lockNames(lock), kinds, keys)
	batch.Queue(statement, kinds, keys).Query(read)
	return tx.SendBatch(ctx, batch).Close()
}
