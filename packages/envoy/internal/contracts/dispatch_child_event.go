package contracts

import "slices"

const (
	DispatchChildAdded    = "child.added"
	DispatchChildRemoved  = "child.removed"
	DispatchChildStatus   = "child.status"
	DispatchChildKeyField = "child_key"
)

// DispatchChildEventTypes names the parent-owned events that also expose the child's project.
// Both the listener and the activity queries must apply the child's visibility to these events.
func DispatchChildEventTypes() []string {
	return []string{DispatchChildAdded, DispatchChildRemoved, DispatchChildStatus}
}

func IsDispatchChildEvent(kind string) bool {
	return slices.Contains(DispatchChildEventTypes(), kind)
}
