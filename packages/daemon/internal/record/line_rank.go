package record

import (
	"log/slog"
	"slices"
	"sort"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// OrderedBefore says whether a comes before b in the line: the keys Dispatch's committed order
// places come first, by place, and the rest follow in creation order, R58's order without rank.
// Creation order is the issue number within its project (claim.IssueNumber), never the key's
// string order, which puts LEGION-10 before LEGION-9. A key that is not <project>-<number> is a
// fault in the input: it comes after every numbered key, by its string, and is logged once.
func OrderedBefore(a, b string, place OrderPlace) bool {
	left, leftPlaced := place(a)
	right, rightPlaced := place(b)
	if leftPlaced != rightPlaced {
		return leftPlaced
	}
	if leftPlaced && left != right {
		return left < right
	}
	return createdBefore(a, b)
}

func createdBefore(a, b string) bool {
	leftProject, leftNumber, leftNumbered := issueNumber(a)
	rightProject, rightNumber, rightNumbered := issueNumber(b)
	switch {
	case leftNumbered != rightNumbered:
		return leftNumbered
	case leftNumbered && leftProject != rightProject:
		return leftProject < rightProject
	case leftNumbered && leftNumber != rightNumber:
		return leftNumber < rightNumber
	}
	return a < b
}

var unnumberedKeys sync.Map

func issueNumber(key string) (string, int, bool) {
	project, number, ok := claim.IssueNumber(key)
	if !ok {
		if _, logged := unnumberedKeys.LoadOrStore(key, struct{}{}); !logged {
			slog.Default().Error("record: an issue key in the waiting line is not <project>-<number>, so the line orders it after every numbered key", "key", key)
		}
	}
	return project, number, ok
}
