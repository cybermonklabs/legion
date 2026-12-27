package record

import "github.com/sjawhar/legion/daemon/internal/dispatch"

type StatusRowKind string

const (
	OrdinaryStatusRow       StatusRowKind = "ordinary"
	PersonHandoverStatusRow StatusRowKind = "person-handover"
	ReassertStatusRow       StatusRowKind = "reassert"
	HandOverStatusRow       StatusRowKind = "hand-over"
	CloseStatusRow          StatusRowKind = "close"
	NextChangeStatusRow     StatusRowKind = "next-change-todo"
)

var StatusRowKinds = []StatusRowKind{OrdinaryStatusRow, PersonHandoverStatusRow, ReassertStatusRow, HandOverStatusRow, CloseStatusRow, NextChangeStatusRow}

type StatusWrite struct {
	Kind              StatusRowKind      `json:"kind"`
	Status            string             `json:"status"`
	ObservedStatus    string             `json:"observedStatus"`
	Reason            string             `json:"reason,omitempty"`
	HandOverTree      string             `json:"handOverTree,omitempty"`
	HandOverLinger    uint64             `json:"handOverLinger,omitempty"`
	CloseGeneration   uint64             `json:"closeGeneration,omitempty"`
	ObservedSeq       int64              `json:"observedSeq,omitempty"`
	ExactClose        *ExactCloseWait    `json:"exactClose,omitempty"`
	Superseded        bool               `json:"superseded,omitempty"`
	CloseReason       *CloseReason       `json:"closeReason,omitempty"`
	CloseDisposition  *CloseDisposition  `json:"closeDisposition,omitempty"`
	CloseWaitEvidence *CloseWaitEvidence `json:"closeWaitEvidence,omitempty"`
}

type CloseWaitEvidence struct {
	Generation   uint64                         `json:"generation"`
	Publications []dispatch.DocumentPublication `json:"publications"`
}

type ExactCloseWait struct {
	Guard         dispatch.ExactCloseGuard `json:"guard"`
	ReasonPosted  bool                     `json:"reasonPosted,omitempty"`
	ReasonRefused *dispatch.Error          `json:"reasonRefused,omitempty"`
	Superseded    bool                     `json:"superseded,omitempty"`
}

type CloseReason struct {
	Posted  bool            `json:"posted,omitempty"`
	Refused *dispatch.Error `json:"refused,omitempty"`
}

type CloseDispositionKind string

const (
	CloseObsolete         CloseDispositionKind = "obsolete"
	CloseLegacy           CloseDispositionKind = "legacy"
	CloseSupersededLanded CloseDispositionKind = "superseded-landed"
	CloseRefused          CloseDispositionKind = "refused"
)

type CloseDisposition struct {
	Kind    CloseDispositionKind      `json:"kind"`
	Detail  string                    `json:"detail"`
	Guard   *dispatch.ExactCloseGuard `json:"guard,omitempty"`
	WriteID string                    `json:"writeId,omitempty"`
	Landed  bool                      `json:"landed,omitempty"`
}

func (d *CloseDisposition) Error() string { return d.Detail }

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
