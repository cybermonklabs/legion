package contracts

import "slices"

const (
	DispatchChildAdded    = "child.added"
	DispatchChildRemoved  = "child.removed"
	DispatchChildStatus   = "child.status"
	DispatchChildKeyField = "child_key"
)

func DispatchChildEventTypes() []string {
	return []string{DispatchChildAdded, DispatchChildRemoved, DispatchChildStatus}
}

func IsDispatchChildEvent(kind string) bool {
	return slices.Contains(DispatchChildEventTypes(), kind)
}
