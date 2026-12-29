package core

type ServerPrioritiesState struct {
	PriorityPageOff bool              `json:"-" dispatch:"private"`
	PriorityShares  priorityShareRead `json:"-" dispatch:"private"`
	PrioritySide    prioritySide      `json:"-" dispatch:"private"`
}
