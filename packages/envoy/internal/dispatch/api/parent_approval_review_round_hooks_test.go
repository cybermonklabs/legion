//go:build testhooks

package api

import (
	"net/http"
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
