package workkit

// IsPriorityZero reports whether priority is 0 (P0): nil, which is none, is not.
func IsPriorityZero(priority *int) bool {
	return priority != nil && *priority == 0
}

// P0Write is what a write of an issue names of the two fields its p0 checks judge: the issue's own
// priority and its parent, each beside whether the write names it at all (parseIssuePriority,
// parseIssueParent). A priority of null clears the issue's own priority, and a parent of null
// detaches the issue: it makes the issue a root.
type P0Write struct {
	Priority      *int    `json:"-" dispatch:"private"`
	NamesPriority bool    `json:"-" dispatch:"private"`
	Parent        *string `json:"-" dispatch:"private"`
	NamesParent   bool    `json:"-" dispatch:"private"`
}

// MovesOrClears reports whether the write is one whose move or clear can make work P0, which
// DecidePatchP0 judges: it names a parent that is an issue, or it clears the issue's
// own priority. A detach alone is not one: to take away the issues above an issue only turns a
// priority it took from them into none (J2 of dispatch://INFRA-5793), so a PATCH that sets no
// parent, and each unlink of a status change's unlink_children, which writes a parent of null, are
// never refused for it. Neither is a write that names a priority from 0 to 3 and no parent, which
// DecidePatchP0 checks against the issue's own priority.
func (write P0Write) MovesOrClears() bool {
	return (write.NamesParent && write.Parent != nil) || (write.NamesPriority && write.Priority == nil)
}

const HiddenAncestor = "an ancestor"

// specWriterArchitectRole is the role of parent's issue_role_session_holders row whose session files a new
// issue with no priority of its own under a P0 parent without the p0 scope
// (RefuseNewChildP0WithoutScope): the architect, the first role of legionclaim.Roles.
const SpecWriterArchitectRole = "architect"
