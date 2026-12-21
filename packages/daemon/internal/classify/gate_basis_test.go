package classify

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// basisAt is LEGION-100's approval of version 3 of its spec, registered at registered.
func basisAt(registered time.Time) record.GateBasis {
	return record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 3,
		Approval: record.EventMark{Seq: 31, At: registered.Add(-time.Hour)}, Approver: "user:alice",
		Reason: "the root's checks serve r1", Session: "ses_architect_208", RegisteredAt: registered}
}

func TestReviewSupersededReadsOnlyThePersonsOwnApproval(t *testing.T) {
	registered := time.Date(2026, 11, 14, 6, 0, 0, 0, time.UTC)
	personal := record.EventMark{Seq: 9, At: registered.Add(-48 * time.Hour)}
	kept := record.OpenOnBasis(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4,
		ApprovedVersion: new(2), ApprovedMark: personal}, basisAt(registered))
	none := record.OpenOnBasis(record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4}, basisAt(registered))

	if ReviewSuperseded(kept, 3, record.EventMark{Seq: 20}) {
		t.Fatalf("a changes request of version 3 reads as followed by an approval on a step a basis opened at version 4, want it the person's to tell: no person approved version 4")
	}
	if !ReviewSuperseded(kept, 1, record.EventMark{Seq: 5}) {
		t.Fatalf("a changes request of version 1 reads as followed by nothing, want it followed by the person's own approval of version 2")
	}
	if ReviewSuperseded(none, 3, record.EventMark{Seq: 20}) {
		t.Fatalf("a changes request reads as followed by an approval on a step no person approved")
	}
}
