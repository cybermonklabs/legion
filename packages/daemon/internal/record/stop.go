package record

// StopCause names what stopped an issue, for the reason a stop writes and for a reader of the
// record. It does not change what a stop does: every cause takes the same stop.
type StopCause string

const (
	// StopBacklog is a person's move of the issue to backlog, icebox or triage.
	StopBacklog StopCause = "backlog"
	// StopLabelRemoved is the removal of the issue's legion label.
	StopLabelRemoved StopCause = "label_removed"
	// StopAncestor is the stop of an issue above this one, in this project or another.
	StopAncestor StopCause = "ancestor"
	// StopCancelled is the close of the issue as cancelled.
	StopCancelled StopCause = "cancelled"
)

// StopInput names one issue a stop reaches, the issue whose stop it is, and what caused it. By may
// name an issue of another project, which is why it is a key rather than a record.
type StopInput struct {
	Issue string
	By    string
	Cause StopCause
}
