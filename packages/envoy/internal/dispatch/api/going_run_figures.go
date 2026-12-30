package api

import (
	"context"
	"errors"
)

// GoingRunCounts is how many command-bar runs of the database work, wait in the queue and wait
// for their person, as one statement read them (goingRunCounts).
type GoingRunCounts struct {
	Working, Queued, Waiting int64
}

func (s *server) goingRunCounts(ctx context.Context) (GoingRunCounts, error) {
	var counts GoingRunCounts
	if s.deps.Store == nil {
		return counts, errors.New("the server has no store to count its command-bar runs in")
	}
	err := s.deps.Store.Pool.QueryRow(ctx, `select
		count(*) filter (where state = 'working'),
		count(*) filter (where state = 'queued'),
		count(*) filter (where state = 'waiting')
		from going_runs where state in ('working', 'queued', 'waiting')`).Scan(&counts.Working, &counts.Queued, &counts.Waiting)
	return counts, err
}

func (s *server) listAnswerBytes() int64 {
	if s.listAnswers == nil {
		return 0
	}
	return s.listAnswers.Held()
}

func (s *server) commentListBytes() int64 {
	c := s.commentLists
	if c == nil {
		return 0
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held
}
