package main

import (
	"math/big"
	"sort"
	"time"
)

type peak struct {
	start, length int64
	units         *big.Rat
}

func (p peak) document(int64) metric {
	m := metric{Units: p.units.RatString()}
	if p.units.Sign() > 0 {
		a, b := iso(p.start), iso(p.start+p.length)
		m.IntervalStart, m.IntervalEnd = &a, &b
	}
	return m
}

type span struct {
	source   string
	from, to int64
}

// spans is the population read from the stream itself: each copy from ready_arrival, or from
// simulation_from for an opening_snapshot carry-in, to copy_outcome or to the boundary.
func (v *validator) spans() []span {
	// A frozen source has one ready instant. Its simultaneous copies have nested open spans,
	// so the longest-lived copy maximizes overlap in every possible window. Collapse copies
	// once, rather than scan all active copies at every rolling-window breakpoint.
	bySource := map[string]span{}
	for _, c := range v.copies {
		from, to := v.h.from+c.at, v.h.from+c.end
		if c.outcome == "open_at_boundary" {
			to = v.h.end
		}
		if previous, ok := bySource[c.source]; ok {
			require(previous.from == from, "frozen source %s has copies with different ready instants", c.source)
			to = max(to, previous.to)
		}
		bySource[c.source] = span{c.source, from, to}
	}
	out := make([]span, 0, len(bySource))
	for _, s := range bySource {
		if s.to > s.from {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].source < out[j].source })
	return out
}

func trafficWeight(t traffic, content bool) int64 {
	if content {
		return t.content
	}
	return t.units
}

type delta struct{ at, weight int64 }

// stepDeltas is the exact integer boundary sweep of a half-open window [start, start+length): a
// point is in windows whose start lies in (at-length, at], and a bound may fall wholly at any
// instant of its own interval, so every window that meets that interval may hold all of it.
func stepDeltas(l *ledger, length int64, content bool) []delta {
	out := []delta{}
	for _, t := range l.traffic {
		w := trafficWeight(t, content)
		if w == 0 {
			continue
		}
		end := t.hi
		if t.hi > t.lo {
			end = t.hi - 1
		}
		out = append(out, delta{t.lo - length + 1, w}, delta{end + 1, -w})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].at < out[j].at })
	return out
}

func modelRate(m openModel, content bool) *big.Rat {
	if content {
		return m.content
	}
	return m.rate
}

// modeledAt evaluates one fixed reset window in linear time over the source spans.
func modeledAt(spans []span, models []openModel, start, length int64, content bool) *big.Rat {
	total := new(big.Rat)
	for _, m := range models {
		rate := modelRate(m, content)
		if rate == nil || rate.Sign() == 0 {
			continue
		}
		open := int64(0)
		for _, s := range spans {
			overlap := max(int64(0), min(s.to, start+length+m.w)-max(s.from, start-m.w))
			open = add(open, overlap, "open source time")
		}
		hours := new(big.Rat).SetFrac(big.NewInt(open), big.NewInt(int64(time.Hour)))
		total.Add(total, hours.Mul(hours, rate))
	}
	return total
}

func (v *validator) peakMetric(l *ledger, length int64, content, models bool) peak {
	type change struct {
		at    int64
		jump  int64
		slope *big.Rat
	}
	changes := []change{}
	for _, d := range stepDeltas(l, length, content) {
		changes = append(changes, change{at: d.at, jump: d.weight})
	}
	if models {
		spans := v.spans()
		for _, m := range l.models {
			rate := modelRate(m, content)
			if rate == nil || rate.Sign() == 0 {
				continue
			}
			perNS := new(big.Rat).Quo(rate, new(big.Rat).SetInt64(int64(time.Hour)))
			for _, s := range spans {
				// The intersection length is a trapezoid of the window start. Its four
				// slope changes are exact, including the triangular equal-length case.
				knots := []int64{s.from - length - m.w, s.to - length - m.w, s.from + m.w, s.to + m.w}
				sort.Slice(knots, func(i, j int) bool { return knots[i] < knots[j] })
				for i, at := range knots {
					slope := new(big.Rat).Set(perNS)
					if i == 1 || i == 2 {
						slope.Neg(slope)
					}
					changes = append(changes, change{at: at, slope: slope})
				}
			}
		}
	}
	sort.Slice(changes, func(i, j int) bool { return changes[i].at < changes[j].at })
	best := peak{length: length, units: new(big.Rat)}
	current, slope := new(big.Rat), new(big.Rat)
	last := int64(0)
	consider := func(at int64, units *big.Rat) {
		if units.Cmp(best.units) > 0 {
			best.start, best.units = at, new(big.Rat).Set(units)
		}
	}
	for i := 0; i < len(changes); {
		at := changes[i].at
		if i > 0 {
			// The count is affine between breakpoints; an integer-nanosecond maximum
			// is at one endpoint. Evaluate before a jump as well as after it.
			before := new(big.Rat).Mul(slope, new(big.Rat).SetInt64(at-last-1))
			before.Add(before, current)
			consider(at-1, before)
			current.Add(current, new(big.Rat).Mul(slope, new(big.Rat).SetInt64(at-last)))
		}
		for ; i < len(changes) && changes[i].at == at; i++ {
			current.Add(current, new(big.Rat).SetInt64(changes[i].jump))
			if changes[i].slope != nil {
				slope.Add(slope, changes[i].slope)
			}
		}
		consider(at, current)
		last = at
	}
	return best
}

func (v *validator) windowMetric(l *ledger, start, end int64, content, models bool) peak {
	total := new(big.Rat)
	for _, t := range l.traffic {
		w := trafficWeight(t, content)
		meets := t.lo < end && (t.hi > start || t.hi == t.lo && t.lo >= start)
		if w != 0 && meets {
			total.Add(total, new(big.Rat).SetInt64(w))
		}
	}
	if models {
		total.Add(total, modeledAt(v.spans(), l.models, start, end-start, content))
	}
	return peak{start: start, length: end - start, units: total}
}
