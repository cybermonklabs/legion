package record

type StatusRowKind string

const (
	OrdinaryStatusRow       StatusRowKind = "ordinary"
	PersonHandoverStatusRow StatusRowKind = "person-handover"
	ReassertStatusRow       StatusRowKind = "reassert"
	HandOverStatusRow       StatusRowKind = "hand-over"
	CloseStatusRow          StatusRowKind = "close"
	NextChangeStatusRow     StatusRowKind = "next-change-todo"
	AdmissionStatusRow      StatusRowKind = "admission"
)

var StatusRowKinds = []StatusRowKind{OrdinaryStatusRow, PersonHandoverStatusRow, ReassertStatusRow, HandOverStatusRow, CloseStatusRow, NextChangeStatusRow, AdmissionStatusRow}

type StatusWrite struct {
	Kind                StatusRowKind `json:"kind"`
	Status              string        `json:"status"`
	ObservedStatus      string        `json:"observedStatus"`
	Reason              string        `json:"reason,omitempty"`
	HandOverTree        string        `json:"handOverTree,omitempty"`
	HandOverLinger      uint64        `json:"handOverLinger,omitempty"`
	CloseGeneration     uint64        `json:"closeGeneration,omitempty"`
	ObservedSeq         int64         `json:"observedSeq,omitempty"`
	AdmissionGeneration uint64        `json:"admissionGeneration,omitempty"`
}

func (StatusWrite) OutboxKind() OutboxKind { return OutboxKindDispatchStatus }

func OrdinaryStatusWrite(status, observed, reason string) StatusWrite {
	return StatusWrite{Kind: OrdinaryStatusRow, Status: status, ObservedStatus: observed, Reason: reason}
}

func PersonHandoverStatusWrite(status, observed string) StatusWrite {
	return StatusWrite{Kind: PersonHandoverStatusRow, Status: status, ObservedStatus: observed}
}

func ReassertStatusWrite(status, observed string, observedSeq int64) StatusWrite {
	return StatusWrite{Kind: ReassertStatusRow, Status: status, ObservedStatus: observed, ObservedSeq: observedSeq}
}

func HandOverStatusWrite(status, observed, tree string, linger uint64) StatusWrite {
	return StatusWrite{Kind: HandOverStatusRow, Status: status, ObservedStatus: observed,
		HandOverTree: tree, HandOverLinger: linger}
}

func CloseStatusWrite(status, observed, reason string, generation uint64) StatusWrite {
	return StatusWrite{Kind: CloseStatusRow, Status: status, ObservedStatus: observed, Reason: reason,
		CloseGeneration: generation}
}

func NextChangeStatusWrite(status, observed string) StatusWrite {
	return StatusWrite{Kind: NextChangeStatusRow, Status: status, ObservedStatus: observed}
}

func AdmissionStatusWrite(generation uint64) StatusWrite {
	return StatusWrite{Kind: AdmissionStatusRow, Status: "in_progress", ObservedStatus: "todo", AdmissionGeneration: generation}
}
