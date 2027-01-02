//go:build testhooks

package statekit

import "context"

type PrioritiesTestHooks struct {
	PriorityPageOff bool         `json:"-" dispatch:"private"`
	PrioritySide    PrioritySide `json:"-" dispatch:"private"`
}

func (h *PrioritiesTestHooks) PriorityPageIsOff() bool { return h.PriorityPageOff }

// PrioritySide fixes the rows that a stored priority= read keeps or drops, in place of the side
// that the planner's statistics give.
type PrioritySide int

const (
	prioritySideOfStatistics PrioritySide = iota
	prioritySideKeep
	prioritySideDrop
)

func (h *PrioritiesTestHooks) AroundPrioritySide(judge func(context.Context, []int16, bool) bool) func(context.Context, []int16, bool) bool {
	if h.PrioritySide == prioritySideOfStatistics {
		return judge
	}
	return func(context.Context, []int16, bool) bool { return h.PrioritySide == prioritySideDrop }
}
