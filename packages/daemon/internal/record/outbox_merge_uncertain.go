package record

import "github.com/sjawhar/legion/daemon/internal/claim"

type MergeUncertain struct {
	ReopenSeq int64         `json:"reopen_seq"`
	Requester claim.Role    `json:"requester"`
	Person    string        `json:"person,omitempty"`
	Request   string        `json:"request"`
	Repo      string        `json:"repository"`
	Missing   []string      `json:"missing"`
	Evidence  MergeEvidence `json:"evidence"`
}

func (MergeUncertain) OutboxKind() OutboxKind { return OutboxKindMergeUncertain }
