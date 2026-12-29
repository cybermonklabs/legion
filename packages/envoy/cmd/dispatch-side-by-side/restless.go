package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// restlessFor is how long the run watches what a side that has not settled still writes.
const restlessFor = 10 * time.Second

// stoppedWorld is a world whose run ended at a request, since a side never settled after it: later requests
// would start from two states.
type stoppedWorld struct {
	Request int `json:"request"`
	// Never names the sides that did not settle.
	Never []string `json:"never"`
	// Unsent counts the lines after the request, which neither side was sent, and unsent holds their routes.
	Unsent int `json:"unsent"`
	unsent map[string]bool
}

// settle settles a side. Where the side has not settled within the bound, it answers what the side still does.
func (r *runner) settle(ctx context.Context, s *sideServers, done *served) (string, error) {
	bound, watched := cmp.Or(r.settleBound, settleBound), cmp.Or(r.restlessFor, restlessFor)
	bounded, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	err := s.settle(bounded, r.client)
	if err == nil || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
		return "", err
	}
	before, err := readChanges(ctx, s.pool, &s.logged)
	if err != nil {
		return "", err
	}
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(watched):
	}
	later, err := readChanges(ctx, s.pool, &s.logged)
	if err != nil {
		return "", err
	}
	done.changes = append(append(done.changes, before...), later...)
	return s.still(ctx, *done, fmt.Sprintf("had not settled after %s; in the next %s it wrote %s", bound, watched, rowsByTable(later)))
}

// still adds to what a side that is not at rest does the tables that hold work it owes.
func (s *sideServers) still(ctx context.Context, done served, does string) (string, error) {
	owed, err := stillOwed(ctx, s.pool, done.changes)
	if err != nil {
		return "", err
	}
	if len(owed) > 0 {
		does += "; still owed: " + strings.Join(owed, ", ")
	}
	return does, nil
}

func rowsByTable(written []sidebyside.ComparisonChange) string {
	if len(written) == 0 {
		return "nothing"
	}
	rows := map[string]int{}
	for _, row := range written {
		rows[row.Table]++
	}
	var tables []string
	for _, table := range slices.Sorted(maps.Keys(rows)) {
		tables = append(tables, fmt.Sprintf("%d rows of %s", rows[table], table))
	}
	return strings.Join(tables, ", ")
}

// stop ends the world at a request that a side did not settle after. The answers are compared; the rows
// and the events are not, since no side's are complete until it settles.
func (r *runner) stop(at int, requests []sidebyside.Request, sides [2]served) error {
	stopped := &stoppedWorld{Request: at, Unsent: len(requests) - at - 1, unsent: map[string]bool{}}
	found := sidebyside.ComparisonDifference{Request: at, Where: "settle", Base: "settled", Head: "settled"}
	for which, does := range map[sidebyside.ComparisonSide]*string{sidebyside.ComparisonBase: &found.Base, sidebyside.ComparisonHead: &found.Head} {
		if sides[which].unsettled != "" {
			*does = sides[which].unsettled
		}
	}
	for which := range sides {
		if sides[which].unsettled != "" {
			stopped.Never = append(stopped.Never, sidebyside.ComparisonSide(which).String())
		}
	}
	for _, request := range requests[at+1:] {
		stopped.unsent[request.Mount] = true
	}
	if requests[at].Sent() {
		r.cmp.setRequest(requests[at].Mount, at)
		r.cmp.here = nil
		r.cmp.PairTokens(sides[sidebyside.ComparisonBase].answer.comparison(), sides[sidebyside.ComparisonHead].answer.comparison())
		replies, err := r.cmp.answers(at, sides[sidebyside.ComparisonBase].answer, sides[sidebyside.ComparisonHead].answer)
		if err != nil {
			return err
		}
		r.log.Differences = append(r.log.Differences, replies...)
	}
	r.log.Differences = append(r.log.Differences, found)
	r.log.Answered = append(r.log.Answered, answeredBy(sides[sidebyside.ComparisonBase].answer))
	r.log.Requests, r.log.Stopped = requests[:at+1], stopped
	return nil
}
