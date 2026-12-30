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

// goingRunCounts counts the runs of the database in three states of going_runs.state: working,
// queued, and waiting, a run whose plan waits for its person.
func (s *server) goingRunCounts(ctx context.Context) (GoingRunCounts, error) {
	var counts GoingRunCounts
	if s.Deps.Store == nil {
		return counts, errors.New("the server has no store to count its command-bar runs in")
	}
	err := s.Deps.Store.Pool.QueryRow(ctx, `select
		count(*) filter (where state = 'working'),
		count(*) filter (where state = 'queued'),
		count(*) filter (where state = 'waiting')
		from going_runs where state in ('working', 'queued', 'waiting')`).Scan(&counts.Working, &counts.Queued, &counts.Waiting)
	return counts, err
}

// listAnswerBytes is the bytes the list-answer cache holds.
func (s *server) listAnswerBytes() int64 {
	if s.ListAnswers == nil {
		return 0
	}
	return s.ListAnswers.Held()
}

// commentListBytes is the bytes the comment-list cache holds.
func (s *server) commentListBytes() int64 {
	c := s.CommentLists
	if c == nil {
		return 0
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	return c.Held
}
