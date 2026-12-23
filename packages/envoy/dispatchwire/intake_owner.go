// Package dispatchwire holds Go request and response types shared with Dispatch clients.
package dispatchwire

// IntakeOwnerKind distinguishes a completed decision from one Dispatch could not establish.
type IntakeOwnerKind string

const (
	IntakeOwnerUnread  IntakeOwnerKind = "unread"
	IntakeOwnerUnowned IntakeOwnerKind = "unowned"
	IntakeOwnerIssue   IntakeOwnerKind = "issue"
)

// IntakeOwner is Dispatch's ownership answer for an exact stored GitHub envelope.
// The issue, when present, belongs to the project in the request path.
type IntakeOwner struct {
	Kind  IntakeOwnerKind `json:"kind"`
	Issue string          `json:"issue,omitempty"`
}

func (o IntakeOwner) Valid() bool {
	switch o.Kind {
	case IntakeOwnerIssue:
		return o.Issue != ""
	case IntakeOwnerUnread, IntakeOwnerUnowned:
		return o.Issue == ""
	default:
		return false
	}
}
