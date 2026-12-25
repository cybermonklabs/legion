package record

import (
	"slices"
	"sort"
)

type OrderPlace func(key string) (int, bool)

func LineByOrder(line []LineEntry, place OrderPlace) []LineEntry {
	ordered := slices.Clone(line)
	if first := slices.IndexFunc(ordered, func(entry LineEntry) bool { return entry.Part == PartStarting }); first >= 0 {
		starting := ordered[first:]
		sort.SliceStable(starting, func(i, j int) bool {
			return OrderedBefore(starting[i].Issue.Key, starting[j].Issue.Key, place)
		})
	}
	placed := map[LinePart]int{}
	for i := range ordered {
		placed[ordered[i].Part]++
		ordered[i].PartPlace = placed[ordered[i].Part]
	}
	return ordered
}

func OrderedBefore(a, b string, place OrderPlace) bool {
	left, leftPlaced := place(a)
	right, rightPlaced := place(b)
	if leftPlaced != rightPlaced {
		return leftPlaced
	}
	if leftPlaced && left != right {
		return left < right
	}
	return a < b
}
