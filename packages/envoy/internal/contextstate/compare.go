package contextstate

import (
	"bytes"
	"fmt"

	"github.com/sjawhar/envoy/listenerwire"
)

// HeadUnchanged is storage's restore comparison: it proves the restored head key unchanged only
// when its sync completed and the newest pre-restore record holds the same head, byte for byte,
// once collect and expected_revision are set aside and each null revision is written as the
// revision it names.
func HeadUnchanged(restored []byte, restoredRevision uint64, record []byte, recordRevision uint64, syncCompleted bool) (bool, error) {
	if !syncCompleted {
		return false, nil
	}
	a, err := comparable(restored, restoredRevision)
	if err != nil {
		return false, fmt.Errorf("the restored head: %w", err)
	}
	b, err := comparable(record, recordRevision)
	if err != nil {
		return false, fmt.Errorf("the newest head record: %w", err)
	}
	return bytes.Equal(a, b), nil
}

func comparable(body []byte, physical uint64) ([]byte, error) {
	h, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](body)
	if err != nil {
		return nil, err
	}
	h.Collect = nil
	// A restore reuses the bucket's revisions, so the revision a write expected proves nothing
	// across it; each rewrite of a head, a collection record among them, names its own.
	h.ExpectedRevision = 0
	NameRevisions(&h, physical)
	return listenerwire.EncodeCatchup(h)
}

// NameRevisions writes each null revision of h, held at revision physical, as the revision it
// names: its registration's identity, its newest change's and its witness's, the witness copied
// before it is written. A rewrite of a head takes it so, since a null it copied would name the
// rewrite's own revision, a new identity.
func NameRevisions(h *listenerwire.CatchupContextHead, physical uint64) {
	if h.Registration.Identity.Revision == nil {
		h.Registration.Identity.Revision = new(physical)
	}
	if h.Change.Identity.Revision == nil {
		h.Change.Identity.Revision = new(physical)
	}
	if w := h.Registration.Witness; w != nil && w.Identity.Revision == nil {
		written := *w
		written.Identity.Revision = new(physical)
		h.Registration.Witness = &written
	}
}
