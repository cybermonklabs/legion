package intake

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestARetargetReachesTheWorkflowAtTheUnchangedHead(t *testing.T) {
	t.Parallel()
	decoded, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", "CAPTURE", capturedRepositories, nil,
		githubEventEnvelope(t, "retarget", map[string]any{
			"kind": "pr", "action": "edited", "number": "42", "head_ref": "legion/LEGION-208", "head_repo": "sjawhar/legion",
			"head_sha": "approved", "base_ref": "release", "updated_at": "2026-12-01T12:00:00Z",
		}), nil)
	fact, ok := decoded.Fact.(PullRequestSynchronized)
	if err != nil || !ok || fact.HeadSHA != "approved" || fact.Base != "release" {
		t.Fatalf("retarget decoded to %#v, %v; want the unchanged approved head on release", decoded.Fact, err)
	}
}

func TestAReviewDismissalReachesTheWorkflowWithItsReviewIdentity(t *testing.T) {
	t.Parallel()
	repository := ghrepo.MustParse("sjawhar/legion")
	fact, _, err := decodeReview(repository, nil, map[string]json.RawMessage{
		"number": json.RawMessage(`"42"`), "action": json.RawMessage(`"dismissed"`),
		"review_id": json.RawMessage(`"17"`), "state": json.RawMessage(`"DISMISSED"`),
		"commit_id": json.RawMessage(`"approved"`), "author": json.RawMessage(`"reviewer[bot]"`),
	})
	review, ok := fact.(PullRequestReview)
	if err != nil || !ok || review.ID != 17 || review.State != "dismissed" || review.CommitID != "approved" {
		t.Fatalf("dismissal decoded to %#v, %v; want dismissed review 17 of approved", fact, err)
	}
}
