package api

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestUngatedChildResultsUseNewestApprovedVerification(t *testing.T) {
	t.Parallel()
	const (
		ownCheck       = "archive-title"
		ownWords       = "The response includes the archive title."
		ownDraftWords  = "The response includes the archive identifier."
		carriedCheck   = "carried"
		laterDraftText = "The read returns 206."
	)
	f := newParentApprovalFixture(t)
	handler := f.rig.handler
	publishGatedSteps(t, handler, f.parent.Project, []string{})
	if steps := listedGatedSteps(t, handler, f.parent.Project); len(steps) != 0 {
		t.Fatalf("project %s gates %v, want no gated steps", f.parent.Project, steps)
	}
	child := f.child(t, f.parentRequirementRef())

	checkResults := func(stage, issue, artifactID, blockID string, version int, words string, approved int) {
		t.Run(stage, func(t *testing.T) {
			results := readResults(t, handler, issue)
			if results.Issue != issue || results.VerificationArtifactID != artifactID {
				t.Fatalf("results are for %s document %s, want %s document %s", results.Issue, results.VerificationArtifactID, issue, artifactID)
			}
			check := checkOf(t, results, blockID)
			if check.Version != version || check.Text != words {
				t.Errorf("check %s at v%d says %q, want v%d saying %q", blockID, check.Version, check.Text, version, words)
			}
			if check.ApprovedVerificationVersion != approved {
				t.Errorf("check %s at v%d was returned as approved in v%d, want %d", blockID, version, check.ApprovedVerificationVersion, approved)
			}
		})
	}

	parentArtifact := readResults(t, handler, f.parent.Key).VerificationArtifactID
	checkResults("ungated-root-reads-approved-words", f.parent.Key, parentArtifact, carriedCheck, 1, parentApprovalReadCheck, 1)

	// The ungated root reads live, but its architect may only carry a check from its approved version.
	parentDraft := f.verification(t, f.parent.Key, f.check(carriedCheck, parentApprovalDraftCheck))
	checkResults("ungated-root-reads-live", f.parent.Key, parentDraft.Artifact.ID, carriedCheck, 2, parentApprovalDraftCheck, 0)
	approvedResults := func(issue string) issueResults {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results?verification=approved", nil, "alice")
		requireTaken(t, "read the standing approved Verification results", response, http.StatusOK)
		var results issueResults
		if err := json.Unmarshal(response.Body.Bytes(), &results); err != nil {
			t.Fatal(err)
		}
		return results
	}
	t.Run("approved-v1-behind-ungated-root-draft", func(t *testing.T) {
		check := checkOf(t, approvedResults(f.parent.Key), carriedCheck)
		if check.Version != 1 || check.ApprovedVerificationVersion != 1 || check.Text != parentApprovalReadCheck {
			t.Errorf("approved read behind draft = v%d approved in v%d %q, want v1 approved in v1 %q",
				check.Version, check.ApprovedVerificationVersion, check.Text, parentApprovalReadCheck)
		}
	})
	t.Run("approved-read-of-draft-only-ungated-root", func(t *testing.T) {
		root := asOfIssue(t, handler, map[string]any{"project": f.parent.Project, "title": "Draft without prior approval"})
		first := f.verification(t, root.Key, gateCheck)
		latest := f.verification(t, root.Key, gateCheckReworded)
		if latest.Artifact.ID != first.Artifact.ID || latest.Version.Number != 2 {
			t.Fatalf("the draft-only control did not publish v2 of one Verification document: %+v", latest)
		}
		live := checkOf(t, readResults(t, handler, root.Key), "k1")
		if live.Version != 2 || live.ApprovedVerificationVersion != 0 {
			t.Fatalf("the draft-only root's live result must be v2 without approval: %+v", live)
		}
		if got := approvedResults(root.Key); len(got.Checks) != 0 {
			t.Errorf("approved read with no approval returned %d checks, want zero", len(got.Checks))
		}
	})

	ownBlock := f.check(ownCheck, ownWords)
	verification := f.verification(t, child.Key, ownBlock)
	artifactID := verification.Artifact.ID
	upload := func(version int, markdown string) {
		t.Helper()
		got := f.verification(t, child.Key, markdown)
		if got.Artifact.ID != artifactID || got.Version.Number != version {
			t.Fatalf("uploaded %s v%d, want %s v%d", got.Artifact.ID, got.Version.Number, artifactID, version)
		}
	}

	checkResults("unapproved-child-reads-live", child.Key, artifactID, ownCheck, 1, ownWords, 0)
	approveVersion(t, handler, artifactID, "alice", 1)
	upload(2, f.check(ownCheck, ownDraftWords))
	checkResults("person-v1-beats-draft-v2", child.Key, artifactID, ownCheck, 1, ownWords, 1)

	upload(3, ownBlock+"\n"+f.check(carriedCheck, parentApprovalReadCheck))
	response := f.approve(t, child.Key, parentApprovalOwnerToken, map[string]any{
		"verification_version": 3,
		"carries":              map[string]string{carriedCheck: f.parentCheckRef()},
	})
	requireTaken(t, "approve the child against the root's approved check, not its draft", response, http.StatusCreated)
	reviews := listReviews(t, handler, artifactID)
	if len(reviews) != 2 || reviews[0].Version != 3 || reviews[0].State != "approved" || reviews[0].Kind != "parent_owner" ||
		reviews[0].ParentIssueKey == nil || *reviews[0].ParentIssueKey != f.parent.Key {
		t.Fatalf("child reviews = %+v, want the parent architect's approval of v3 over Alice's approval of v1", reviews)
	}
	upload(4, ownBlock+"\n"+f.check(carriedCheck, parentApprovalDraftCheck))
	checkResults("parent-v3-beats-person-v1-and-draft-v4", child.Key, artifactID, carriedCheck, 3, parentApprovalReadCheck, 3)

	approveVersion(t, handler, artifactID, "alice", 4)
	upload(5, ownBlock+"\n"+f.check(carriedCheck, laterDraftText))
	checkResults("person-v4-beats-parent-v3-and-draft-v5", child.Key, artifactID, carriedCheck, 4, parentApprovalDraftCheck, 4)
	checkResults("unchanged-check-in-person-approved-v4", child.Key, artifactID, ownCheck, 3, ownWords, 4)
}
