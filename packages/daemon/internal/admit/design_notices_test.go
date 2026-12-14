package admit

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A design decision's notice carries where Dispatch recorded the review it reports (the live
// event's mark), so when nobody in the tree hears it and the outbox keeps it for the root's next
// start, the kept decision is weighed against the cached approval by Dispatch's own order and not
// by the daemon's clock (dispatch://INFRA-3136 R2).
func TestADesignDecisionsNoticeCarriesDispatchsMarkOfTheReview(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	seedSlotted(t, pool, "LEGION-100", "A")
	seedArchitectSession(t, pool, "LEGION-100", architect.ID)
	seedApproval(t, pool, record.DesignApproval{Issue: "LEGION-100", ArtifactID: "artifact-root"})
	changes := record.EventMark{Seq: 5, At: fixedNow.Add(-time.Minute)}
	applyFact(t, pool, admission, "changes-v4", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactChangesRequested, Version: 4, Reason: "name the rollback path", Mark: changes, Actor: alice})
	if told := issueNotices(t, pool, "LEGION-100", "design-changes-requested"); len(told) != 1 || told[0].Review.Seq != changes.Seq ||
		!told[0].Review.At.Equal(changes.At) {
		t.Fatalf("design-changes-requested notices = %#v, want one carrying the review's mark %#v", told, changes)
	}
	approved := record.EventMark{Seq: 6, At: fixedNow}
	applyFact(t, pool, admission, "approved-v4", intake.DispatchArtifact{Key: "LEGION-100", ArtifactID: "artifact-root",
		Kind: intake.DispatchArtifactApproved, Version: 4, Mark: approved, Actor: alice})
	if approvals := issueNotices(t, pool, "LEGION-100", "design-approved"); len(approvals) != 1 || approvals[0].Review.Seq != approved.Seq ||
		!approvals[0].Review.At.Equal(approved.At) {
		t.Fatalf("design-approved notices = %#v, want one carrying the approval's mark %#v", approvals, approved)
	}
}
