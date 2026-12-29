package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestParentApprovalTakesNewChecksWithoutReadingUnlinkedParentVerification(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	read := dispatchRequest(t, f.rig.handler, http.MethodGet,
		"/api/v1/issues/"+f.parent.Key+"/artifacts/verification-md", nil, "alice")
	requireTaken(t, "read the parent's existing Verification document", read, http.StatusOK)
	parent := decodeBody[model.Artifact](t, read)
	storeDeclaredVersion(t, f.rig.database, parent.ID, 1, declaredVariant{
		name: "stored Verification from a newer build", unknown: true,
	})

	newCheck := f.check("new-check", "The read gives the entry's title.")
	for _, test := range []struct {
		name, check string
		carries     map[string]string
	}{
		{name: "linked", check: f.check("carried", parentApprovalReadCheck), carries: map[string]string{"carried": f.parentCheckRef()}},
		{name: "omitted map", check: newCheck},
		{name: "empty map", check: newCheck, carries: map[string]string{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			child := f.child(t, f.parentRequirementRef())
			verification := f.verification(t, child.Key, test.check)
			input := map[string]any{"verification_version": 1}
			if test.carries != nil {
				input["carries"] = test.carries
			}
			response := f.approve(t, child.Key, parentApprovalOwnerToken, input)
			if len(test.carries) != 0 {
				requireParentApprovalNotice(t, response, parent.ID, "version 1", "cannot check")
				if reviews := listReviews(t, f.rig.handler, verification.Artifact.ID); len(reviews) != 0 {
					t.Errorf("the unreadable linked document left reviews: %+v", reviews)
				}
			} else {
				requireTaken(t, "approve a new check with no link to parent Verification", response, http.StatusCreated)
				f.requireReview(t, verification.Artifact.ID, 1)
			}
			f.requireNoAsk(t, child.Key)
		})
	}
}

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
