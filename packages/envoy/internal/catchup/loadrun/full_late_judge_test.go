//go:build catchupload

package loadrun

import (
	"slices"
	"time"
)

type fullLateMade struct {
	fullLateConsumer
	server string
	last   uint64
}

type fullLateStretch struct {
	asked, answered time.Time
	from, until     uint64
	copies          uint64
}

type fullLateEnd struct {
	at             time.Time
	through, until uint64
}

type fullLateGet struct {
	asked  time.Time
	number uint64
}

type fullLateVerdict struct {
	behind, gets int
	without      uint64
	excused      int
}

func (v fullLateVerdict) verdict() string {
	switch {
	case v.without != 0 || v.gets != 0:
		return "missed"
	case v.excused != 0 || v.behind == 0:
		return "not judged"
	default:
		return "held"
	}
}

func fullJudgeLate(made []fullLateMade, stretches []fullLateStretch, ends []fullLateEnd, gets []fullLateGet) (result fullLateVerdict) {
	made = slices.Clone(made)
	slices.SortFunc(made, func(a, b fullLateMade) int { return a.at.Compare(b.at) })
	for _, consumer := range made {
		if consumer.server == plainMember(fullLate) && consumer.last != 0 && consumer.last < consumer.from {
			result.behind++
		}
	}
	type interval struct {
		asked       time.Time
		first, last uint64
	}
	var excused []interval
	for _, stretch := range stretches {
		if stretch.until < stretch.from {
			continue
		}
		missing := stretch.until - stretch.from + 1 - min(stretch.copies, stretch.until-stretch.from+1)
		if missing == 0 {
			continue
		}
		var tails []fullLateEnd
		for _, tail := range ends {
			if !tail.at.Before(stretch.asked) && !tail.at.After(stretch.answered) && tail.until == stretch.until && tail.through >= stretch.from-1 && tail.through < tail.until {
				tails = append(tails, tail)
			}
		}
		if len(tails) != 1 {
			result.without += missing
			continue
		}
		tail := tails[0]
		first, count := tail.through+1, tail.until-tail.through
		i := slices.IndexFunc(made, func(consumer fullLateMade) bool { return consumer.at.After(tail.at) })
		if i < 0 {
			i = len(made)
		}
		eligible := i >= 6 && count <= missing
		for j := max(0, i-6); j < i; j++ {
			consumer := made[j]
			eligible = eligible && consumer.server == plainMember(fullLate) && consumer.last != 0 && consumer.last < first
		}
		if !eligible {
			result.without += missing
			continue
		}
		result.without += missing - count
		result.excused++
		excused = append(excused, interval{stretch.asked, first, tail.until})
	}
	for _, get := range gets {
		if !slices.ContainsFunc(excused, func(stretch interval) bool {
			return get.number >= stretch.first && get.number <= stretch.last && !get.asked.Before(stretch.asked)
		}) {
			result.gets++
		}
	}
	return result
}

func fullLateCatchup(looks []fullLateLook, near uint64) (elapsed time.Duration, speed float64, caught bool) {
	first := slices.IndexFunc(looks, func(look fullLateLook) bool { return look.server != 0 })
	if first < 0 {
		return -1, 0, false
	}
	for _, look := range looks[first:] {
		if look.server != 0 && look.server >= look.mailbox-min(near, look.mailbox) {
			elapsed = look.at.Sub(looks[first].at)
			if elapsed > 0 && look.server > looks[first].server {
				speed = float64(look.server-looks[first].server) / elapsed.Seconds()
			}
			return elapsed, speed, true
		}
	}
	return -1, 0, false
}

func fullLateRemainder(speeds []float64, near uint64, total int) int {
	var sum float64
	for _, speed := range speeds {
		sum += speed
	}
	return min(total, int(near)+int(20*sum/float64(len(speeds))))
}
