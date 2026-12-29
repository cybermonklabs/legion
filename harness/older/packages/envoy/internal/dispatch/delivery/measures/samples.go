package measures

import (
	"cmp"
	"math"
	"slices"
	"sort"
)

type SortedSamples struct {
	merged []float64
	lists  [][]float64
	n      int
}

func (s SortedSamples) Len() int { return s.n }

func (s SortedSamples) At(k int) float64 {
	if s.lists == nil {
		return s.merged[k]
	}
	if k == s.n-1 {
		largest := math.Inf(-1)
		for _, list := range s.lists {
			largest = max(largest, list[len(list)-1])
		}
		return largest
	}
	value, _ := kth(s.lists, k)
	return value
}

func (s SortedSamples) adjacent(k int) (float64, float64) {
	if s.lists == nil {
		return s.merged[k], s.merged[k+1]
	}
	return kth(s.lists, k)
}

func (s SortedSamples) Max() float64 { return s.At(s.n - 1) }

func (s SortedSamples) Quantile(p float64) float64 {
	i := float64(float64(s.n-1) * p)
	lo := int(math.Floor(i))
	if lo+1 >= s.n {
		return s.At(s.n - 1)
	}
	low, high := s.adjacent(lo)
	return interpolateQuantile(low, high, i-float64(lo))
}

func interpolateQuantile(low, high, frac float64) float64 {
	diff := high - low
	if !math.IsInf(diff, 0) && !math.IsNaN(diff) {
		return low + float64(diff*frac)
	}
	switch {
	case frac == 0 || low == high:
		return low
	case math.IsInf(low, 0) && math.IsInf(high, 0):
		return math.NaN()
	case math.IsInf(low, 0):
		return low
	case math.IsInf(high, 0):
		return high
	}
	return float64(low*(1-frac)) + float64(high*frac)
}

func MergedSamples(parts []DayPart, series string) SortedSamples {
	var lists [][]float64
	n, ascending := 0, true
	for _, part := range parts {
		if part.Series != series || len(part.Samples) == 0 {
			continue
		}
		lists = append(lists, part.Samples)
		n += len(part.Samples)
		ascending = ascending && ascends(part.Samples)
	}
	switch {
	case len(lists) == 0:
		return SortedSamples{}
	case ascending && len(lists) == 1:
		return SortedSamples{merged: lists[0], n: n}
	case ascending:
		return SortedSamples{lists: lists, n: n}
	}
	merged := slices.Concat(lists...)
	slices.Sort(merged)
	return SortedSamples{merged: merged, n: n}
}

func ascends(samples []float64) bool {
	return slices.IsSorted(samples) && SortableSamples(samples)
}

func SortableSamples(samples []float64) bool {
	for _, value := range samples {
		if math.IsNaN(value) || value == 0 && math.Signbit(value) {
			return false
		}
	}
	return true
}

func kth(lists [][]float64, k int) (float64, float64) {
	windows := make([]listWindow, len(lists))
	for i, list := range lists {
		windows[i] = listWindow{list: i, hi: len(list)}
	}
	for {
		live, total := 0, 0
		for i := range windows {
			if w := windows[i]; w.hi > w.lo {
				w.middle = lists[w.list][w.lo+(w.hi-w.lo)/2]
				windows[i], windows[live] = windows[live], w
				live, total = live+1, total+w.hi-w.lo
			}
		}
		slices.SortFunc(windows[:live], func(a, b listWindow) int { return cmp.Compare(a.middle, b.middle) })
		pivot, seen := windows[live-1].middle, 0
		for i := range live {
			seen += windows[i].hi - windows[i].lo
			if 2*seen >= total {
				pivot = windows[i].middle
				break
			}
		}
		less, equal := 0, 0
		for i := range windows {
			w := &windows[i]
			values := lists[w.list][w.lo:w.hi]
			w.below = w.lo + sort.SearchFloat64s(values, pivot)
			w.through = w.lo + sort.Search(len(values), func(j int) bool { return values[j] > pivot })
			less += w.below - w.lo
			equal += w.through - w.below
		}
		switch {
		case k < less:
			for i := range windows {
				windows[i].hi = windows[i].below
			}
		case k+1 < less+equal:
			return pivot, pivot
		case k < less+equal:
			next := math.Inf(1)
			for _, w := range windows {
				if list := lists[w.list]; w.through < len(list) {
					next = min(next, list[w.through])
				}
			}
			return pivot, next
		default:
			k -= less + equal
			for i := range windows {
				windows[i].lo = windows[i].through
			}
		}
	}
}

type listWindow struct {
	list, lo, hi, below, through int
	middle                       float64
}
