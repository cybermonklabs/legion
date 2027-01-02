package core

type ServerPrioritiesState struct {
	PriorityShares priorityShareRead `json:"-" dispatch:"private"`
}
