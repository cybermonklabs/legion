package activitytimeline

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

// WorkTimeClassifier is the version of the store's classifier whose states the detail names: an
// interval of another version counts as Unknown time, as the prototype's workTimeClassification
// counts it.
const WorkTimeClassifier = "r6-2026-12-22.2"

// CountedOutcome is the outcome of the store's classifier sets that the detail's time reads; the
// sets of other outcomes are not a measure of the session's time.
const CountedOutcome = "ok"

// CountedClock is the clock of an interval that the detail's time counts.
const CountedClock = "whole"

var workTimeParts = map[string]func(*SessionParts) *int64{
	"model":        func(p *SessionParts) *int64 { return &p.Work },
	"tool_work":    func(p *SessionParts) *int64 { return &p.Work },
	"message_wait": func(p *SessionParts) *int64 { return &p.Waiting },
	"poll_loop":    func(p *SessionParts) *int64 { return &p.Waiting },
	"parked":       func(p *SessionParts) *int64 { return &p.Waiting },
	"stalled":      func(p *SessionParts) *int64 { return &p.Stalled },
	"interrupted":  func(p *SessionParts) *int64 { return &p.Interrupted },
}

func countedIntervals(set StateSetRow, frontier time.Time) []StateInterval {
	var counted []StateInterval
	for _, interval := range set.Intervals {
		if !frontier.IsZero() {
			interval.EndedAt = earlierOf(interval.EndedAt, frontier)
		}
		if interval.Clock == CountedClock && interval.Counted && interval.EndedAt.After(interval.StartedAt) {
			counted = append(counted, interval)
		}
	}
	slices.SortStableFunc(counted, func(a, b StateInterval) int { return a.StartedAt.Compare(b.StartedAt) })
	return counted
}

func windowIntervals(window activity.Window, counted []StateInterval) []SessionInterval {
	intervals := []SessionInterval{}
	for _, interval := range counted {
		end := interval.EndedAt
		if !window.Touches(interval.StartedAt, &end) {
			continue
		}
		targets := interval.WaitTargets
		if targets == nil {
			targets = []WaitTarget{}
		}
		intervals = append(intervals, SessionInterval{
			From:        laterOf(interval.StartedAt, window.From),
			To:          earlierOf(interval.EndedAt, window.To),
			State:       interval.State,
			WaitKind:    interval.WaitKind,
			WaitTargets: targets,
		})
	}
	return intervals
}

type timeSpan struct {
	from time.Time
	to   time.Time
}

func sessionParts(window activity.Window, classifier string, counted []StateInterval, session timeSpan) SessionParts {
	var parts SessionParts
	for _, interval := range windowIntervals(window, counted) {
		ms := interval.To.Sub(interval.From).Milliseconds()
		part, named := workTimeParts[interval.State]
		if classifier != WorkTimeClassifier || !named {
			parts.Unknown += ms
			continue
		}
		*part(&parts) += ms
	}
	for _, gap := range outsideIntervals(window, counted, session) {
		if gap.residual {
			parts.ResidualGap += gap.to.Sub(gap.from).Milliseconds()
		} else {
			parts.OutsideClassifier += gap.to.Sub(gap.from).Milliseconds()
		}
	}
	return parts
}

type timeGap struct {
	from     time.Time
	to       time.Time
	residual bool
}

func outsideIntervals(window activity.Window, counted []StateInterval, session timeSpan) []timeGap {
	if !session.to.After(session.from) || !window.Touches(session.from, &session.to) {
		return nil
	}
	lo := laterOf(session.from, window.From)
	hi := earlierOf(session.to, window.To)
	ranges := []timeSpan{{lo, lo}, {hi, hi}}
	var first, last time.Time
	for i, interval := range counted {
		if i == 0 || interval.StartedAt.Before(first) {
			first = interval.StartedAt
		}
		if i == 0 || interval.EndedAt.After(last) {
			last = interval.EndedAt
		}
		if !interval.StartedAt.Before(hi) || !interval.EndedAt.After(lo) {
			continue
		}
		ranges = append(ranges, timeSpan{laterOf(lo, interval.StartedAt), earlierOf(hi, interval.EndedAt)})
	}
	slices.SortFunc(ranges, func(a, b timeSpan) int {
		if c := a.from.Compare(b.from); c != 0 {
			return c
		}
		return a.to.Compare(b.to)
	})
	var gaps []timeGap
	previous := ranges[0].to
	for _, r := range ranges[1:] {
		if previous.Before(r.from) {
			inside := len(counted) > 0 && previous.After(first) && r.from.Before(last)
			gaps = append(gaps, timeGap{from: previous, to: r.from, residual: inside})
		}
		previous = laterOf(previous, r.to)
	}
	return gaps
}

func laterOf(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func earlierOf(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
