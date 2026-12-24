package signals

import (
	"math"
	"slices"
	"time"
)

func IdleShare(holders int, idleSince []time.Time, at time.Time, after time.Duration) float64 {
	if holders == 0 {
		return 0
	}
	long := 0
	for _, since := range idleSince {
		if !since.Add(after).After(at) {
			long++
		}
	}
	return float64(long) / float64(holders)
}

func IdleAt(c Coverage, holders int, idleSince []time.Time, at time.Time, after time.Duration) Value {
	if !c.held(at) {
		return Value{}
	}
	return Value{Recorded: true, Value: IdleShare(holders, idleSince, at, after)}
}

func IdleNext(c Coverage, holders int, idleSince []time.Time, at time.Time, after time.Duration, limit float64) (time.Time, bool) {
	moments := slices.Clone(c.Edges)
	for _, since := range idleSince {
		moments = append(moments, since.Add(after))
	}
	return FirstChange(at, moments, func(t time.Time) bool {
		return IdleAt(c, holders, idleSince, t, after).Binds(limit)
	})
}

type Wait struct {
	Added, Left time.Time
}

func QueueWait(waits []Wait, at, known time.Time) time.Duration {
	var exits []time.Duration
	var longest time.Duration
	for _, wait := range waits {
		switch {
		case wait.Added.After(known):
		case wait.Left.IsZero() || wait.Left.After(known):
			longest = max(longest, at.Sub(wait.Added))
		case wait.Left.After(at.Add(-QueueExitSpan)):
			exits = append(exits, wait.Left.Sub(wait.Added))
		}
	}
	return max(medianDuration(exits), longest)
}

func QueueAt(c Coverage, waits []Wait, at time.Time) Value {
	if !c.held(at) {
		return Value{}
	}
	return Value{Recorded: true, Value: QueueWait(waits, at, at).Hours()}
}

func QueueNext(c Coverage, waits []Wait, at time.Time, limit float64) (time.Time, bool) {
	reach, reachable := reachOf(limit)
	moments := slices.Clone(c.Edges)
	for _, wait := range waits {
		switch {
		case wait.Added.After(at):
		case wait.Left.IsZero() || wait.Left.After(at):
			if reachable {
				moments = append(moments, wait.Added.Add(reach))
			}
		case wait.Left.After(at.Add(-QueueExitSpan)):
			moments = append(moments, wait.Left.Add(QueueExitSpan))
		}
	}
	return FirstChange(at, moments, func(t time.Time) bool {
		return Value{Recorded: c.held(t), Value: QueueWait(waits, t, at).Hours()}.Binds(limit)
	})
}

func reachOf(limit float64) (time.Duration, bool) {
	if math.IsNaN(limit) || limit*float64(time.Hour) >= math.MaxInt64 {
		return 0, false
	}
	if limit <= 0 {
		return 0, true
	}
	d := time.Duration(math.Ceil(limit * float64(time.Hour)))
	for i := 0; i < 4 && d > 0 && (d-1).Hours() >= limit; i++ {
		d--
	}
	for i := 0; i < 4 && d.Hours() < limit; i++ {
		d++
	}
	return d, true
}

func medianDuration(waits []time.Duration) time.Duration {
	if len(waits) == 0 {
		return 0
	}
	slices.Sort(waits)
	middle := len(waits) / 2
	if len(waits)%2 == 1 {
		return waits[middle]
	}
	return (waits[middle-1] + waits[middle]) / 2
}

func KillCount(kills []time.Time, at, known time.Time) int {
	return max(upTo(kills, earlier(at, known))-upTo(kills, at.Add(-KillSpan)), 0)
}

func KillsAt(c Coverage, kills []time.Time, at time.Time) Value {
	if !c.held(at) {
		return Value{}
	}
	return Value{Recorded: true, Value: float64(KillCount(kills, at, at))}
}

func KillsNext(c Coverage, kills []time.Time, at time.Time, limit float64) (time.Time, bool) {
	moments := slices.Clone(c.Edges)
	for _, kill := range kills[upTo(kills, at.Add(-KillSpan)):upTo(kills, at)] {
		moments = append(moments, kill.Add(KillSpan))
	}
	return FirstChange(at, moments, func(t time.Time) bool {
		return Value{Recorded: c.held(t), Value: float64(KillCount(kills, t, at))}.Binds(limit)
	})
}

type Minute struct {
	Uncached int64
	Limit    int64
}

type Series func(start time.Time) (Minute, bool)

func MinuteBefore(at time.Time) time.Time { return at.Truncate(time.Minute).Add(-time.Minute) }

func ProviderAt(read Series, at time.Time) Value {
	minute, held := read(MinuteBefore(at))
	if !held || minute.Limit <= 0 {
		return Value{}
	}
	return Value{Recorded: true, Value: float64(minute.Uncached) / float64(minute.Limit)}
}

func ProviderNext(read Series, at, through time.Time, limit float64) (time.Time, bool) {
	now := ProviderAt(read, at).Binds(limit)
	for boundary := at.Truncate(time.Minute).Add(time.Minute); !boundary.After(through); boundary = boundary.Add(time.Minute) {
		if ProviderAt(read, boundary).Binds(limit) != now {
			return boundary, true
		}
	}
	return time.Time{}, false
}
