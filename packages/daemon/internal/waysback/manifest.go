package waysback

import (
	"io"
)

// ManifestFormat is the only format ReadManifest reads.
const ManifestFormat = 1

// Manifest is what the runner needs to know of the release a rollback goes to: its migrations, the
// outbox kinds its daemon decodes, and for each procedure of packages/daemon/internal/store whether
// the release lacks the change the procedure takes back.
type Manifest struct {
	Format      int               `json:"format"`
	Revision    string            `json:"revision"`
	Migrations  []int             `json:"migrations"`
	OutboxKinds []string          `json:"outboxKinds"`
	Procedures  []ProcedureAnswer `json:"procedures"`
}

// ProcedureAnswer is a procedure's answer for one target: Applies is true when Feature is not an
// ancestor of the target's revision.
type ProcedureAnswer struct {
	File    string `json:"file"`
	Feature string `json:"feature"`
	Applies bool   `json:"applies"`
}

func ReadManifest(r io.Reader) (Manifest, error) {
	return Manifest{}, nil
}

func (m Manifest) Encode(w io.Writer) error {
	return nil
}
