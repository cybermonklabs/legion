//go:build testhooks

package core

type prioritiesTestHooks struct {
	PriorityPageOff bool         `json:"-" dispatch:"private"`
	PrioritySide    PrioritySide `json:"-" dispatch:"private"`
}

func (h *prioritiesTestHooks) PriorityPageIsOff() bool { return h.PriorityPageOff }

// PrioritySide fixes the rows that a stored priority= read keeps or drops, in place of the side
// that the planner's statistics give.
type PrioritySide int

const (
	prioritySideOfStatistics PrioritySide = iota
	prioritySideKeep
	prioritySideDrop
)

func (h *prioritiesTestHooks) BeforePrioritySide() (drops, fixed bool) {
	return h.PrioritySide == prioritySideDrop, h.PrioritySide != prioritySideOfStatistics
}
