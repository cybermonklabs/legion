package search

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	listenFor   = 3 * time.Second
	missingMost = 1000
	textsAtOne  = 16
)

func (r *run) first(ctx context.Context) (whole bool, err error) {
	state, err := r.state(ctx, "")
	if err != nil {
		return false, err
	}
	if len(state.Missing) <= missingMost {
		r.beginAt(max(state.FirstSeq, 1))
		whole, err := r.filtered(ctx)
		if whole || err != nil {
			return whole, err
		}
		r.found, r.withheld, r.size, r.stopped = nil, nil, 0, false
		if later := r.clock.Now().Add(listenFor); later.After(r.searchEnd) {
			r.searchEnd = later
		}
		if state, err = r.state(ctx, ""); err != nil {
			return false, err
		}
	}
	r.last = state.LastSeq
	r.beginAt(max(state.FirstSeq, 1))
	return false, nil
}

func (r *run) state(ctx context.Context, topic string) (bus.TopicState, error) {
	state, err := bus.ReadTopicState(ctx, r.api(), bus.Stream, topic)
	if err == nil && state.LastSeq < r.last {
		err = bus.ErrStreamWentBack
	}
	return state, err
}

func (r *run) filtered(ctx context.Context) (whole bool, err error) {
	from, err := r.open(ctx, 1, r.filters)
	if err != nil {
		return false, err
	}
	var (
		asked, until time.Time
		waits        = from.waits()
		listens      = listenFor
		came         []Message
		count        uint64
		counts       []counted
	)
	asked = r.clock.Now()
	for {
		if !waits && counts == nil {
			if counts, err = r.counts(ctx); err != nil {
				return false, err
			}
			until = r.clock.Now().Add(listens)
		}
		if counts != nil && !slices.ContainsFunc(counts, func(c counted) bool { return c.lacks(came) }) {
			return r.complete(counts), nil
		}
		if r.stopped {
			return r.endEarly(ctx)
		}
		now := r.clock.Now()
		end := r.searchEnd
		if counts != nil {
			end = until
		} else if quiet := asked.Add(listenFor); len(came) == 0 && quiet.Before(end) {
			end = quiet
		}
		wait := end.Sub(now)
		if wait <= 0 {
			switch {
			case len(came) == 0 && counts == nil:
				waits, listens = false, 0
				continue
			case len(came) > 0 && (counts == nil || r.searchEnd.Sub(now) < listenFor):
				return r.endEarly(ctx)
			default:
				return false, nil
			}
		}
		most := min(r.question.Limit-len(r.found), textsAtOne)
		entries, err := from.pull(ctx, most, wait)
		inTime := r.clock.Now().Sub(now) < wait
		for _, one := range entries {
			if count++; one.count != count || one.Seq <= r.reached {
				return false, nil
			}
			if r.meet(ctx, one.Message, true); r.reached < one.Seq {
				break
			}
			if came = append(came, one.Message); r.stopped {
				break
			}
		}
		switch {
		case errors.Is(err, nats.ErrNoResponders) && count == 0:
			if err := r.clock.Sleep(ctx, pullAgain); err != nil {
				return false, err
			}
		case err != nil:
			return false, nil
		case len(entries) > 0:
			waits = entries[len(entries)-1].pending > 0 && (len(entries) == most || !inTime)
		}
	}
}

type counted struct {
	bus.TopicState
	filter string
}

func (r *run) counts(ctx context.Context) ([]counted, error) {
	var all []counted
	for _, filter := range r.filters {
		state, err := r.state(ctx, filter)
		if err != nil {
			return nil, err
		}
		all = append(all, counted{TopicState: state, filter: filter})
	}
	return all, nil
}

func (c counted) lacks(came []Message) bool {
	held := uint64(0)
	for _, m := range came {
		if c.Holds(m.Seq) && bus.SubjectContains(c.filter, m.Subject) {
			held++
		}
	}
	return held < c.Messages
}

func (r *run) complete(counts []counted) bool {
	state := slices.MinFunc(counts, func(a, b counted) int { return cmp.Compare(a.LastSeq, b.LastSeq) })
	if len(state.Missing) > missingMost {
		return false
	}
	r.last, r.reached, r.missing = state.LastSeq, state.LastSeq, state.Missing
	return true
}

func (r *run) endEarly(ctx context.Context) (whole bool, err error) {
	state, err := r.state(ctx, "")
	if err != nil {
		return false, err
	}
	behind := slices.IndexFunc(state.Missing, func(seq uint64) bool { return seq > r.reached })
	if behind >= 0 {
		state.Missing = state.Missing[:behind]
	}
	if len(state.Missing) > missingMost {
		return false, nil
	}
	r.early, r.missing = true, state.Missing
	return true, nil
}
