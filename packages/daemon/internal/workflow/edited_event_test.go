package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// GitHub's `edited` event, a change of the title, the body or the base, names the head GitHub held
// at the edit and moves no head. An edit that leaves the base as recorded changes nothing and asks
// no read of the merge state, though it names an older head of the same second as the push the
// record holds; an edit of the base records the new base and keeps the recorded head, and the
// approval stays yes: a change of the base resets nothing (the owner's answer of 2026-12-19).
func TestAnEditedEventChangesTheBaseAloneAndNeverTheHead(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	edited := func(base string) intake.PullRequestSynchronized {
		return intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: headOne,
			Base: base, UpdatedAt: at, Edited: true}
	}
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "U"}, phase.Merging)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
		Branch: "legion/LEGION-208", HeadSHA: headTwo, HeadUpdatedAt: at, Base: "main"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim",
		Decision: &record.ReviewDecision{State: "approved", Head: headTwo, ReviewID: 11}})
	engine := mergingEngine()
	var reads []PullRequestKey
	engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }

	applyRefusingNothing(t, pool, engine, edited("main"))
	if pr := recordedPR(t, pool, "LEGION-208"); pr.HeadSHA != headTwo || pr.Base != "main" || len(reads) != 0 {
		t.Fatalf("after an edit of the title the pull request is at %s on %s with merge-state reads %v, want %s on main and no read",
			pr.HeadSHA, pr.Base, reads, headTwo)
	}
	if got := reviewerRow(t, pool).Decision; got == nil || got.EndedReason != "" {
		t.Fatalf("after an edit of the title the approval is %+v, want it standing", got)
	}

	applyRefusingNothing(t, pool, engine, edited("release"))
	if pr := recordedPR(t, pool, "LEGION-208"); pr.HeadSHA != headTwo || pr.Base != "release" {
		t.Fatalf("after an edit of the base the pull request is at %s on %s, want %s on release", pr.HeadSHA, pr.Base, headTwo)
	}
	if got := reviewerRow(t, pool).Decision; got == nil || got.State != "approved" || got.EndedReason != "" {
		t.Fatalf("after an edit of the base the approval is %+v, want it yes: a base change resets nothing", got)
	}
}
