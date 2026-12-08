package api

import (
	"io"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

// forkHeadSHA is the head of the fork's pull request a test's handoffGitHub lists.
const forkHeadSHA = "f0f0000000000000000000000000000000000f0f"

// The implementer's completion reads the open pull request on the issue's branch through
// githubrest.Client.OpenPullRequestOn, which takes a listed pull request only when its head is in
// its own base repository (its fork matrix is githubrest's
// TestOpenPullRequestOnTakesOnlyAHeadInItsOwnBaseRepository). Here GitHub lists a fork's #43 on the
// branch and the issue's own is closed: the branch has no open pull request of the repository's
// own, so the completion is refused and nothing is recorded.
func TestHandoffCompleteTakesNoPullRequestOfAFork(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fork, g.pullState = true, "closed" })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.writeHandoff("implement", 1)
	recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, HandoffID: written, HandoffVersion: 1})

	at, row, pr := handoffRecord(t, h, "LEGION-208")
	if recorder.Code != http.StatusConflict {
		t.Fatalf("the completion with only the fork's pull request open answered %d %s, want 409 HANDOFF_NO_PULL_REQUEST; the record holds %+v",
			recorder.Code, recorder.Body, pr)
	}
	refused(t, recorder, http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
	if at != phase.Implementing || row != nil || pr != nil {
		t.Fatalf("after the refusal LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with neither", at, row, pr)
	}
}
