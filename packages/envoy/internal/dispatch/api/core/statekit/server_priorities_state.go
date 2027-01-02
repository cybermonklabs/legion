package statekit

type ServerPrioritiesState struct {
	PriorityShares priorityShareRead `json:"-" dispatch:"private"`
}
