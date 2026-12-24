package record

type TaskAttestationRead struct {
	Generation          uint64 `json:"generation"`
	Task                string `json:"task"`
	Attempt             int    `json:"attempt"`
	AttestationPosition int    `json:"attestationPosition,omitempty"`
	AttestationEntry    int64  `json:"attestationEntry,omitempty"`
}

func (TaskAttestationRead) OutboxKind() OutboxKind { return OutboxKindTaskAttestationRead }
