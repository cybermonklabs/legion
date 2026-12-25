//go:build catchupload

package loadrun

import (
	"fmt"
	"math"
	"slices"
	"time"
)

func share(kind string) float64 {
	if kind == "daemon" {
		return 11
	}
	return 789
}

func clockGain(span time.Duration) float64 {
	return 1.08 * math.Ceil(span.Seconds()/1080)
}

func (r *Report) CheckAdmission(tenTimes, floor bool) error {
	if !r.SlotsHeldAtStart {
		return fmt.Errorf("the measured window began before every slot was held")
	}
	for _, kind := range []string{"session", "daemon"} {
		var admitted, refused uint64
		for _, second := range r.Seconds {
			counts := second.Kinds[kind]
			admitted += counts.Tokens
			for _, count := range counts.ServiceRefusals {
				refused += count
			}
		}
		if admitted == 0 {
			return fmt.Errorf("kind %s admitted no reads", kind)
		}
		if tenTimes && float64(refused) >= float64(admitted)*.01 {
			return fmt.Errorf("kind %s refused %d reads against %d admitted (%.4f%%), want below 1%%", kind, refused, admitted, 100*float64(refused)/float64(admitted))
		}
		if floor && kind == "daemon" && float64(admitted) < .95*11*float64(len(r.Seconds)) {
			return fmt.Errorf("daemon admitted %d, want at least %.2f", admitted, .95*11*float64(len(r.Seconds)))
		}
		for _, width := range []int{1, 10} {
			for start := 0; start+width <= len(r.Seconds); start++ {
				var count uint64
				from := r.Started.Add(time.Duration(start) * time.Second)
				until := from.Add(time.Duration(width) * time.Second)
				for _, second := range r.Seconds[start : start+width] {
					count += second.Kinds[kind].Tokens
				}
				_, held := r.slotIntegral(from, until)
				holders := 0
				for _, fraction := range held {
					if fraction > 0 {
						holders++
					}
				}
				burst := 789.0
				if kind == "daemon" {
					burst = 11 * float64(holders)
				}
				cap := share(kind)*(float64(width)+clockGain(time.Duration(width)*time.Second)) + burst
				if float64(count) > cap {
					return fmt.Errorf("kind %s seconds [%d,%d) admitted %d above %.4f (holders %d)", kind, start, start+width, count, cap, holders)
				}
				if floor && kind == "session" && width == 10 && float64(count) < .95*789*10 {
					return fmt.Errorf("session seconds [%d,%d) admitted %d, want at least %.2f", start, start+width, count, .95*789*10)
				}
			}
		}
		spans := [][2]int{{0, len(r.Seconds)}}
		for start := 0; start+10 <= len(r.Seconds); start++ {
			spans = append(spans, [2]int{start, start + 10})
		}
		for _, span := range spans {
			from := r.Started.Add(time.Duration(span[0]) * time.Second)
			until := r.Started.Add(time.Duration(span[1]) * time.Second)
			fractionSeconds, maxFraction := r.slotIntegral(from, until)
			admittedByReplica := map[int]uint64{}
			for _, second := range r.Seconds[span[0]:span[1]] {
				for replica, kinds := range second.ReplicaTokens {
					admittedByReplica[replica] += kinds[kind]
				}
			}
			for replica, count := range admittedByReplica {
				burst := math.Max(1, share(kind)*maxFraction[replica])
				if kind == "daemon" {
					burst = 11
				}
				cap := share(kind)*(fractionSeconds[replica]+clockGain(until.Sub(from))*maxFraction[replica]) + burst
				if float64(count) > cap {
					return fmt.Errorf("replica %d kind %s seconds [%d,%d) admitted %d above slot allowance %.4f (%f fraction-seconds, burst %.4f)", replica, kind, span[0], span[1], count, cap, fractionSeconds[replica], burst)
				}
			}
		}
	}
	return nil
}

func (r *Report) slotIntegral(from, until time.Time) (map[int]float64, map[int]float64) {
	integral, maximum := map[int]float64{}, map[int]float64{}
	last, held := map[int]time.Time{}, map[int]int{}
	changes := slices.Clone(r.SlotChanges)
	slices.SortFunc(changes, func(a, b SlotChange) int {
		if a.Replica != b.Replica {
			return a.Replica - b.Replica
		}
		if a.Order < b.Order {
			return -1
		}
		if a.Order > b.Order {
			return 1
		}
		return 0
	})
	add := func(replica int, end time.Time) {
		start := last[replica]
		if start.Before(from) {
			start = from
		}
		if end.After(until) {
			end = until
		}
		if end.After(start) {
			fraction := float64(held[replica]) / 72
			integral[replica] += end.Sub(start).Seconds() * fraction
			maximum[replica] = max(maximum[replica], fraction)
		}
	}
	for _, change := range changes {
		if _, ok := last[change.Replica]; ok {
			add(change.Replica, change.At)
		}
		last[change.Replica], held[change.Replica] = change.At, change.Held
	}
	for replica := range last {
		add(replica, until)
	}
	return integral, maximum
}
