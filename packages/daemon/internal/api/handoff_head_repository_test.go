package api

import (
	"io"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// forkHeadSHA is the head of the fork's pull request a test's handoffGitHub lists.
const forkHeadSHA = "f0f0000000000000000000000000000000000f0f"

// A fork's open pull request on a branch with the same name is not the task's own pull request.
// An unknown number waits without listing it and only the issue's own opened event releases it.
func TestHandoffCompleteTakesNoPullRequestOfAFork(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fork, g.pullState = true, "closed" })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	written := implementer.report("implement", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA, Report: written}))
	if served := github.serves(); len(served) != 0 {
		t.Errorf("GitHub served %v, want no read that could take the fork's pull request", served)
	}
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA || pr != nil {
		t.Fatalf("with only the fork's pull request open, want the report held without a pull request; got %s, %+v, %+v", at, row, pr)
	}
	applyEntryFact(t, h, handoffEngine(), "opened-42", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-208", Base: "main",
		HeadSHA: headSHA, UpdatedAt: github.pullUpdatedAt,
	})
	assertIssuePhase(t, h, phase.Testing)
}

func TestHandoffCompleteRefusesANumberedDetailWhoseHeadIsInAFork(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.pullHeadRepo = "acme/widgets-fork" })
	h := newWorkflowHandoffHarness(t, github, io.Discard)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", pushedSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
		Commit: headSHA, Report: implementer.report("implement", 1)}), http.StatusConflict, "HANDOFF_NO_PULL_REQUEST")
	if served := github.serves(); !slices.Equal(served, []string{"pulls/42"}) {
		t.Errorf("GitHub served %v, want only the recorded number", served)
	}
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil || pr == nil || pr.HeadSHA != pushedSHA {
		t.Fatalf("the refusal changed phase, the report, or the pull request head: %s, %+v, %+v", at, row, pr)
	}
}
