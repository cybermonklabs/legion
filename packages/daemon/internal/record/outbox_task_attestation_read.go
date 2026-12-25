package record

// TaskAttestationRead compares the task's recorded head with its attested inputs. The attempt,
// and the step position and entry when supplied, fence the read to the work it serves.
type TaskAttestationRead struct {
	Generation          uint64 `json:"generation"`
	Task                string `json:"task"`
	Attempt             int    `json:"attempt"`
	AttestationPosition int    `json:"attestationPosition,omitempty"`
	AttestationEntry    int64  `json:"attestationEntry,omitempty"`
}

func (TaskAttestationRead) OutboxKind() OutboxKind { return OutboxKindTaskAttestationRead }
