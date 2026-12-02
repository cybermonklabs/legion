package sim

import (
	"slices"
	"strings"
)

// oldestFirstRule orders the line by arrival, the oldest first, and by issue key where two
// issues arrived in the same instant, so one window gives one order.
type oldestFirstRule struct{}

// Order sorts line by arrival and answers it.
func (oldestFirstRule) Order(line []IssueState) []IssueState {
	slices.SortStableFunc(line, func(a, b IssueState) int {
		if arrival := a.Arrived.Compare(b.Arrived); arrival != 0 {
			return arrival
		}
		return strings.Compare(a.Key, b.Key)
	})
	return line
}

func init() {
	mustRegister(Priority, Rule[PriorityRule]{
		Name: "oldest-first",
		Doc:  "order the line by arrival, the oldest first",
		New:  func(Params) (PriorityRule, error) { return oldestFirstRule{}, nil },
	})
}
