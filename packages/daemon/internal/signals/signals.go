package signals

import (
	"cmp"
	"slices"
	"sort"
	"time"
)

const (
	Idle      = "idle"
	Queue     = "queue"
	Provider  = "provider"
	Kills     = "kills"
	Approvals = "approvals"
)

var order = []string{Idle, Queue, Provider, Kills, Approvals}

func Names() []string { return slices.Clone(order) }

const DefaultIdleAfter = time.Hour

const (
	QueueExitSpan = 6 * time.Hour
	KillSpan      = time.Hour
)

type Value struct {
	Recorded bool
	Value    float64
}

func (v Value) Binds(limit float64) bool { return v.Recorded && v.Value >= limit }

type Coverage struct {
	Held  func(time.Time) bool
	Edges []time.Time
}

func (c Coverage) held(at time.Time) bool { return c.Held == nil || c.Held(at) }

func FirstChange(at time.Time, moments []time.Time, binds func(time.Time) bool) (time.Time, bool) {
	slices.SortFunc(moments, time.Time.Compare)
	now := binds(at)
	for _, moment := range slices.CompactFunc(moments, time.Time.Equal) {
		if moment.After(at) && binds(moment) != now {
			return moment, true
		}
	}
	return time.Time{}, false
}

func upTo(ts []time.Time, at time.Time) int {
	return sort.Search(len(ts), func(i int) bool { return ts[i].After(at) })
}

func earlier(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func WaitsOnDefault(askedOf, assignee, defaultAssignee string) bool {
	return defaultAssignee != "" && cmp.Or(askedOf, assignee, defaultAssignee) == defaultAssignee
}
