package signals

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"
)

type QueueEvent struct {
	ID          int64
	Repo        string
	PullRequest int
	At          time.Time
	Enters      bool
}

type pullKey struct {
	repo   string
	number int
}

type MergeQueue struct {
	waits []Wait
	open  map[pullKey]int
	seen  map[int64]struct{}
}

func (q *MergeQueue) Apply(e QueueEvent) bool {
	if e.ID > 0 {
		if _, seen := q.seen[e.ID]; seen {
			return false
		}
		if q.seen == nil {
			q.seen = make(map[int64]struct{})
		}
		q.seen[e.ID] = struct{}{}
	}
	return q.fold(e)
}

func (q *MergeQueue) fold(e QueueEvent) bool {
	pull := pullKey{repo: e.Repo, number: e.PullRequest}
	open, standing := q.open[pull]
	switch {
	case e.Enters && !standing:
		if q.open == nil {
			q.open = make(map[pullKey]int)
		}
		q.waits = append(q.waits, Wait{Added: e.At})
		q.open[pull] = len(q.waits) - 1
		return true
	case !e.Enters && standing:
		q.waits[open].Left = e.At
		delete(q.open, pull)
		return true
	}
	return false
}

func (q *MergeQueue) Waits() []Wait { return q.waits }

func WaitsOf(events []QueueEvent) []Wait {
	seen := make(map[int64]bool)
	byPull := make(map[pullKey][]QueueEvent)
	for _, e := range events {
		if e.ID > 0 {
			if seen[e.ID] {
				continue
			}
			seen[e.ID] = true
		}
		pull := pullKey{repo: e.Repo, number: e.PullRequest}
		byPull[pull] = append(byPull[pull], e)
	}
	var q MergeQueue
	for _, pull := range slices.SortedFunc(maps.Keys(byPull), func(a, b pullKey) int {
		return cmp.Or(strings.Compare(a.repo, b.repo), cmp.Compare(a.number, b.number))
	}) {
		history := byPull[pull]
		slices.SortStableFunc(history, func(a, b QueueEvent) int { return a.At.Compare(b.At) })
		for _, e := range history {
			q.fold(e)
		}
	}
	slices.SortStableFunc(q.waits, func(a, b Wait) int { return a.Added.Compare(b.Added) })
	return q.waits
}
