package api

import (
	"io"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

const forkHeadSHA = "f0f0000000000000000000000000000000000f0f"

func TestHandoffCompleteTakesNoPullRequestOfAFork(t *testing.T) {
	t.Parallel()
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fork, g.pullState = true, "closed" })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 1)
	recorder := h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written})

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
