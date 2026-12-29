package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestParentApprovalSpecRefusalTakesPrecedenceOverVerificationNotice(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	for _, name := range []string{"missing Verification", "stale Verification"} {
		t.Run(name, func(t *testing.T) {
			child := f.child(t, f.parentRequirementRef())
			var verificationID string
			notice := []string{child.Key, "Verification"}
			if name == "stale Verification" {
				first := f.verification(t, child.Key, f.check("new-check", parentApprovalReadCheck))
				current := f.verification(t, child.Key, f.check("new-check", parentApprovalDraftCheck))
				if first.Version.Number != 1 || current.Artifact.ID != first.Artifact.ID || current.Version.Number != 2 {
					t.Fatalf("Verification uploads = %s v%d then %s v%d, want v1 then v2 of one document",
						first.Artifact.ID, first.Version.Number, current.Artifact.ID, current.Version.Number)
				}
				verificationID = first.Artifact.ID
				notice = []string{verificationID, "version 2"}
			}
			input := map[string]any{"verification_version": 1}
			requireParentApprovalNotice(t, f.approve(t, child.Key, parentApprovalOwnerToken, input), notice...)

			input["spec_version"] = 1
			response := f.approve(t, child.Key, parentApprovalOwnerToken, input)
			if response.Code != http.StatusConflict {
				t.Errorf("parent approval with %s: status=%d body=%s, want 409", name, response.Code, response.Body)
			} else if code, reason := refusalOf(t, response); code != "PARENT_APPROVAL_NEEDS_PERSON" ||
				!strings.Contains(reason, child.PrimaryArtifactID) || !strings.Contains(reason, "read-title") {
				t.Errorf("refusal = %s: %s, want the unlinked requirement read-title of %s", code, reason, child.PrimaryArtifactID)
			}
			if reviews := listReviews(t, f.rig.handler, child.PrimaryArtifactID); len(reviews) != 0 {
				t.Errorf("spec refusal left spec reviews: %+v", reviews)
			}
			if verificationID != "" {
				if reviews := listReviews(t, f.rig.handler, verificationID); len(reviews) != 0 {
					t.Errorf("spec refusal left Verification reviews: %+v", reviews)
				}
			}
			f.requireNoAsk(t, child.Key)
		})
	}
}
