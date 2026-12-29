//go:build testhooks

package api

import (
	"testing"
)

func TestParentApprovalNamesAnUnreadableStoredVersion(t *testing.T) {
	t.Parallel()
	f := newParentApprovalFixture(t)
	child := f.child(t, f.parentRequirementRef())
	input := map[string]any{"spec_version": 1, "divides": map[string]string{"read-title": f.parentRequirementRef()}}
	storeDeclaredVersion(t, f.rig.database, f.parent.PrimaryArtifactID, 1, declaredVariant{
		name: "stored spec from a newer build", unknown: true,
	})
	response := f.approve(t, child.Key, parentApprovalOwnerToken, input)
	requireParentApprovalNotice(t, response, f.parent.PrimaryArtifactID, "version 1")
	if reviews := listReviews(t, f.rig.handler, child.PrimaryArtifactID); len(reviews) != 0 {
		t.Fatalf("the unreadable parent document left a review: %+v", reviews)
	}
}
