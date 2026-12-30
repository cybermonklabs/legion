package contracts

import "slices"

const (
	DispatchChildAdded    = "child.added"
	DispatchChildRemoved  = "child.removed"
	DispatchChildStatus   = "child.status"
	DispatchChildKeyField = "child_key"
)

// DispatchChildEventTypes names the parent-owned events that also expose the child's project.
// The listener and the records of a project's issues must apply the child's visibility to these events.
// Dispatch's event routes leave it to the row security of the events table.
func DispatchChildEventTypes() []string {
	return []string{DispatchChildAdded, DispatchChildRemoved, DispatchChildStatus}
}

func IsDispatchChildEvent(kind string) bool {
	return slices.Contains(DispatchChildEventTypes(), kind)
}

// IsDispatchResultEvent reports whether an event tells of a check result. It belongs to the check's issue, and its
// payload names the issue that recorded the result.
func IsDispatchResultEvent(kind string) bool {
	return kind == "result.recorded" || kind == "result.retracted"
}

// UndeliveredProjectsField is the member of a role.undelivered payload that has the projects of the event which reached no
// session: a reader must see each of them. An empty entry stands for a condition that no project's key tells. Dispatch stores it
// while anything may be hidden from somebody, for the listener, which cannot look that event up.
const UndeliveredProjectsField = "event_projects"

// DispatchSecondIssueField is the payload member that names an event's second issue, whose project a reader must see
// beside that of the event's own issue. It is empty for an event that has none.
func DispatchSecondIssueField(kind string) string {
	switch {
	case IsDispatchChildEvent(kind):
		return DispatchChildKeyField
	case IsDispatchResultEvent(kind):
		return "issue"
	}
	return ""
}
