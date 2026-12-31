package record

type StatusRowKind string

const (
	OrdinaryStatusRow       StatusRowKind = "ordinary"
	PersonHandoverStatusRow StatusRowKind = "person-handover"
	HandOverStatusRow       StatusRowKind = "hand-over"
	CloseStatusRow          StatusRowKind = "close"
)

var StatusRowKinds = []StatusRowKind{OrdinaryStatusRow, PersonHandoverStatusRow, HandOverStatusRow, CloseStatusRow}

// StatusWrite is the payload of a status row. ApprovalSeq is the sequence of the person's approval
// that a person's handover of a stopped root names, which the writer checks before it attributes
// the todo. HandOverLeft marks the hand-over a root's done queues for a member whose Dispatch parent
// is outside the tree: the writer drops it unless the member still carries the legion label, is not
// stopped, and, while the tree lingers, has a parent outside the tree in the Dispatch read the write
// is made against. The tree's linger expiry takes over such a row that no lane has begun to write. A
// lane that drops such a row before it asks Dispatch, since the status moved, queues the linger's
// hand-over in its place once the linger has passed (workflow Engine.HandOverAtLingerEnd).
type StatusWrite struct {
	Kind            StatusRowKind `json:"kind"`
	Status          string        `json:"status"`
	ObservedStatus  string        `json:"observedStatus"`
	Reason          string        `json:"reason,omitempty"`
	HandOverTree    string        `json:"handOverTree,omitempty"`
	HandOverLinger  uint64        `json:"handOverLinger,omitempty"`
	HandOverLeft    bool          `json:"handOverLeft,omitempty"`
	CloseGeneration uint64        `json:"closeGeneration,omitempty"`
	ApprovalSeq     int64         `json:"approvalSeq,omitempty"`
}

func (StatusWrite) OutboxKind() OutboxKind { return OutboxKindDispatchStatus }

// ArchitectDisplayStatus reports whether only the issue architect can request the status.
func ArchitectDisplayStatus(status string) bool {
	return status == "testing" || status == "needs_review"
}

func OrdinaryStatusWrite(status, observed, reason string) StatusWrite {
	return StatusWrite{Kind: OrdinaryStatusRow, Status: status, ObservedStatus: observed, Reason: reason}
}

func PersonHandoverStatusWrite(status, observed string) StatusWrite {
	return StatusWrite{Kind: PersonHandoverStatusRow, Status: status, ObservedStatus: observed}
}

func HandOverStatusWrite(status, observed, tree string, linger uint64) StatusWrite {
	return StatusWrite{Kind: HandOverStatusRow, Status: status, ObservedStatus: observed,
		HandOverTree: tree, HandOverLinger: linger}
}

// CloseRequest asks Dispatch's verified close for the issue: Dispatch decides from its own basis
// and commits done, and the daemon takes the close from the issue's event. The reason is posted
// on the issue once Dispatch accepts.
func CloseRequest(observed, reason string, generation uint64) StatusWrite {
	return StatusWrite{Kind: CloseStatusRow, Status: DoneStatus, ObservedStatus: observed, Reason: reason,
		CloseGeneration: generation}
}

// CloseLook is what stays of a close request that a newer write of its issue dropped. It asks
// Dispatch for nothing: its reason is posted only if that request had closed the issue before.
func CloseLook(reason string, generation uint64) StatusWrite {
	return CloseRequest(DoneStatus, reason, generation)
}

// OnlyLooks reports whether a close row is a CloseLook. A close is never requested over done.
func (w StatusWrite) OnlyLooks() bool {
	return w.Kind == CloseStatusRow && w.ObservedStatus == DoneStatus
}

const onlyLooksSQL = `payload->>'kind' = '` + string(CloseStatusRow) + `' and payload->>'observedStatus' = '` + DoneStatus + `'`
