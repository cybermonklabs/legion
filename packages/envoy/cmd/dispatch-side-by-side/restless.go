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

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
	"github.com/sjawhar/envoy/internal/dispatch/sidebyside/comparison"
	"github.com/sjawhar/envoy/internal/dispatch/store/sqlstate"
)

const restlessFor = 10 * time.Second

type stoppedWorld struct {
	Request int      `json:"request"`
	Never   []string `json:"never"`
	Refused []string `json:"refused,omitempty"`
	Unsent  int      `json:"unsent"`
	unsent  map[string]bool
}

func (stopped stoppedWorld) why() string {
	var does []string
	if len(stopped.Never) > 0 {
		does = append(does, "after which the "+strings.Join(stopped.Never, " and the ")+" never settled")
	}
	if len(stopped.Refused) > 0 {
		does = append(does, "where the store of the "+strings.Join(stopped.Refused, " and that of the ")+" refused a write of its Setup")
	}
	return strings.Join(does, " and ")
}

func refusalOf(err error) string {
	state := sqlstate.Read(err)
	if !state.IntegrityConstraintViolation() && !state.DataException() && !state.Is(pgerrcode.RaiseException) {
		return ""
	}
	if detail := state.PgError().Detail; detail != "" {
		return err.Error() + ": " + detail
	}
	return err.Error()
}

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

func rowsByTable(written []comparison.Change) string {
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

func stoppedAt(at, unsent int, sides [2]served) (*stoppedWorld, comparison.Difference) {
	stopped := &stoppedWorld{Request: at, Unsent: unsent, unsent: map[string]bool{}}
	found := comparison.Difference{Request: at, Where: "settle", Base: "settled", Head: "settled"}
	if sides[comparison.Base].refused != "" || sides[comparison.Head].refused != "" {
		found.Where, found.Base, found.Head = "Setup", "written", "written"
	}
	for which, does := range []*string{comparison.Base: &found.Base, comparison.Head: &found.Head} {
		switch side := sides[which]; {
		case side.refused != "":
			*does = side.refused
			stopped.Refused = append(stopped.Refused, comparison.Side(which).String())
		case side.unsettled != "":
			*does = side.unsettled
			stopped.Never = append(stopped.Never, comparison.Side(which).String())
		}
	}
	if len(stopped.Never)+len(stopped.Refused) == 0 {
		return nil, found
	}
	return stopped, found
}

func (r *runner) stop(stopped *stoppedWorld, found comparison.Difference, requests []sidebyside.Request, sides [2]served) error {
	at, left, right := stopped.Request, sides[comparison.Base], sides[comparison.Head]
	for _, request := range requests[at+1:] {
		stopped.unsent[request.Mount] = true
	}
	if requests[at].Sent() {
		r.cmp.SetRequest(requests[at].Mount, at)
		r.cmp.here = nil
		r.cmp.PairTokens(left.answer, right.answer)
		replies, err := r.cmp.answers(requests[at].Caller, left, right)
		if err != nil {
			return err
		}
		r.log.Differences = append(r.log.Differences, replies...)
	}
	r.log.Differences = append(r.log.Differences, found)
	r.log.Answered = append(r.log.Answered, answeredBy(left.answer))
	r.log.Requests, r.log.Stopped = requests[:at+1], stopped
	return nil
}
