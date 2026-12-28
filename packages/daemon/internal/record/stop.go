package record

// StopCause names what stopped an issue, for the reason a stop writes and for a reader of the
// record. It does not change what a stop does: every cause takes the same stop.
type StopCause string

const (
	// StopBacklog is a move of the issue to backlog, icebox or triage by a person or the
	// project's controller, its verification park included.
	StopBacklog StopCause = "backlog"
	// StopLabelRemoved is the removal of the issue's legion label.
	StopLabelRemoved StopCause = "label_removed"
	// StopCancelled is the close of the issue as cancelled.
	StopCancelled StopCause = "cancelled"
)

// StopInput names one issue a stop reaches, the issue whose stop it is, and what caused it. By may
// name an issue of another project, which is why it is a key rather than a record.
type StopInput struct {
	Issue string
	By    string
	Cause StopCause

	// BySeq is the Dispatch sequence of By's own event that made the stop, in By's own project: the
	// by_seq Dispatch's notice of the stop carries to each open descendant of By. A stop that knows
	// it claims (issue, By, BySeq) on each issue it marks or releases, so the same stop reaching an
	// issue again by another route applies nothing there. Zero where the entry does not know it.
	BySeq int64

	// LeaveStatus is set when the caller owns the named issue's leave.
	LeaveStatus string

	// SparesIssue leaves the named issue itself unmarked, so the stop holds only what lies beneath
	// it. A managing parent's park of its child is one (R35): that parent may resume the child it
	// parked, which a mark on the child refuses, while R36 holds the open issues beneath the child.
	SparesIssue bool

	Alone bool
}
