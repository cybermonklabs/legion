//go:build e2e

// The late push tests an implementer's outstanding forward merge after GitHub releases the review
// round. A fresh review would send work to a reviewer whose round already passed.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	afterReviewHead = "1111111111111111111111111111111111111111"
	afterMergeHead  = "2222222222222222222222222222222222222222"
)

//nolint:paralleltest // this proof shares the NATS stream and daemon log named by the live test environment.
func TestAForwardMergeInAcceptingAsksNoReviewLive(t *testing.T) {
	forwardMergeAfterReviewLive(t, phase.Accepting)
}

//nolint:paralleltest // this proof shares the NATS stream and daemon log named by the live test environment.
func TestAForwardMergeInRetroAsksNoReviewLive(t *testing.T) {
	forwardMergeAfterReviewLive(t, phase.Retro)
}

func forwardMergeAfterReviewLive(t *testing.T, landing phase.Phase) {
	t.Helper()
	r := &conflictMergerLive{conflictLive: conflictLive{liveIssueProof: newLiveIssueProof(t,
		"scripts/e2e/conflict-"+string(landing)+".sh", conflictBase, "a forward merge after the reviewer's approval")}}
	also := conflictRulesFor(conflictBase, false)
	merge := map[string]any{
		"sha": afterMergeHead, "commit": map[string]string{"message": "Merge " + conflictBase},
		"parents": []map[string]string{{"sha": afterReviewHead}, {"sha": liveBaseSHA}},
	}
	also["/compare/"+afterReviewHead+"..."+afterMergeHead] = map[string]any{
		"status": "ahead", "total_commits": 2, "commits": []any{map[string]string{"sha": liveBaseSHA}, merge},
	}
	also["/compare/"+conflictBase+"..."+afterMergeHead] = map[string]any{
		"status": "ahead", "total_commits": 2, "commits": []any{map[string]string{"sha": afterReviewHead}, merge},
	}
	r.serveGitHub(&liveGitHub{sha: afterReviewHead, also: also, reportEmptyChecks: true})
	r.seedImplementing(afterReviewHead)
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: r.token(claim.RoleArchitect), Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	writePrompt(t, r.cfg, r.token(claim.RoleArchitect))
	r.bootLogged()
	var reviewer *liveClaimant

	signOff := func() {
		r.arch.startTurn("")
		status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": r.arch.grant(), "issue": r.key}, false)
		if status != http.StatusOK {
			t.Fatalf("the architect's sign-off = %d %s, want 200", status, body)
		}
		r.arch.endTurn()
		r.waitFor("the issue in retro", func(got api.Issue) bool { return got.Phase == phase.Retro })
		r.imp.takeTask("Phase: retro")
		r.note("read back: the architect signed off and the implementer took its retro task")
	}

	r.step("step1-the-implementer-and-tester-finish-and-the-reviewer-starts", func() {
		r.arch = r.claimant(claim.RoleArchitect, "ses_architect")
		r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
		r.imp.startTurn("")
		if status, failure := r.imp.complete("implemented", afterReviewHead, "", r.imp.report("implement")); status != http.StatusOK {
			t.Fatalf("implementer's completion = %d %+v, want 200", status, failure)
		}
		r.imp.endTurn()
		r.waitFor("the issue in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })
		tester := r.claimant(claim.RoleTester, "ses_tester")
		tester.takeTask("Phase: testing")
		if status, failure := tester.complete("tested", afterReviewHead, "pass", tester.report("test")); status != http.StatusOK {
			t.Fatalf("tester's completion = %d %+v, want 200", status, failure)
		}
		tester.endTurn()
		r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
		reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
		reviewer.takeTask("Phase: reviewing")
		r.published(r.key)
		r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
		r.note("read back: %s is reviewing at %s; the reviewer's registered connection is working", r.key, afterReviewHead)
	})

	r.step("step2-the-approved-conflicting-head-owes-a-forward-merge", func() {
		r.github.mu.Lock()
		r.github.conflicting, r.github.mergeState = true, "dirty"
		r.github.mu.Unlock()
		r.publishBasePush()
		bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
		first := r.awaitLogged(conflictFirstReadLine, r.key, bound)
		second := r.awaitLogged(conflictSecondReadLine, r.key, bound)
		r.awaitLogged(conflictNoMergeLine, r.key, bound)
		r.awaitHeard(claim.RoleReviewer, 1, bound)
		r.published(r.key)
		r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
		if pr := r.pullRequestOf(r.key); pr.MergeForward != nil {
			t.Fatalf("the active review has a merge request before its completion: %+v", pr.MergeForward)
		}
		req := reviewCompletion("approve", afterReviewHead)
		req.Summary = "technical review passed; required CI cannot run"
		req.Report = reviewHandoffReport(r.key, reviewer.session, req)
		status, failure := reviewer.completeWith(req)
		if status != http.StatusOK {
			t.Fatalf("reviewer's approval at completion = %d %+v, want 200", status, failure)
		}
		bound = testwait.Bounded(t, time.Minute, time.Second)
		asked := r.awaitLogged(conflictAskedLine, r.key, bound)
		if asked.Attrs["phase"] != string(phase.Reviewing) || asked.Attrs["why"] != string(record.ConflictCheckNotGreen) {
			t.Fatalf("the conflict asked %+v, want reviewing with its required check not green", asked.Attrs)
		}
		r.awaitHeard(claim.RoleImplementer, 1, bound)
		r.awaitHeard(claim.RoleReviewer, 1, bound)
		if got := r.issue(r.key); got.Phase != phase.Reviewing {
			t.Fatalf("the confirmed conflict left the issue in %s, want reviewing until GitHub reports a mergeable head", got.Phase)
		}
		r.note("read back: the second read ran %s after the first; the completion approved %s, and the conflict kept the round open",
			second.at.Sub(first.at).Round(time.Second), afterReviewHead)
		reviewer.endTurn()

		// The implementer began its merge before GitHub reported the same head mergeable.
		r.github.mu.Lock()
		r.github.conflicting, r.github.mergeState = false, "clean"
		r.github.mu.Unlock()
		r.publishBasePush()
		r.waitFor("GitHub's clean read moving the issue to accepting", func(got api.Issue) bool { return got.Phase == phase.Accepting })
		if pr := r.pullRequestOf(r.key); pr.HeadSHA != afterReviewHead || pr.Approval == nil || !pr.Approval.Yes ||
			pr.MergeForward == nil || pr.MergeForward.Withdrawn || pr.MergeForward.Landed != "" {
			t.Fatalf("before the delayed push: got head %s, approval %+v and ask %+v, want the approved head %s and the outstanding ask",
				pr.HeadSHA, pr.Approval, pr.MergeForward, afterReviewHead)
		}
		r.note("read back: GitHub's clean read released %s to accepting before the implementer's merge landed", r.key)
		if landing == phase.Retro {
			signOff()
		}
		r.published(r.key)
		r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	})

	r.step("step3-the-forward-merge-lands-in-"+string(landing)+"-with-no-review", func() {
		r.pushAs(afterReviewHead, afterMergeHead, "Merge branch '"+conflictBase+"'", implementerLogin)
		logged := r.awaitLogged("workflow: the merge forward landed", r.key, testwait.Remaining(t))
		if logged.Attrs["phase"] != string(landing) || logged.Attrs["landed"] != afterMergeHead {
			t.Fatalf("the landing logged %+v, want %s at %s", logged.Attrs, landing, afterMergeHead)
		}
		pr := r.pullRequestOf(r.key)
		if pr.MergeForward == nil || pr.MergeForward.Landed != afterMergeHead || pr.MergeForward.Asked() != claim.RoleImplementer {
			t.Fatalf("the pull request holds %+v, want the implementer's merge landed at %s", pr.MergeForward, afterMergeHead)
		}
		if pr.Approval == nil || !pr.Approval.Yes {
			t.Fatalf("the merge of %s left approval %+v, want the existing approval to stand at %s", conflictBase, pr.Approval, afterMergeHead)
		}
		var reviewQueued bool
		if err := r.st.Pool().QueryRow(t.Context(), `select exists (
			select 1 from outbox where issue = $1 and kind = 'merge_forward' and payload->>'step' = 'review'
		)`, r.key).Scan(&reviewQueued); err != nil {
			t.Fatalf("read pending forward reviews: %v", err)
		}
		if reviewQueued {
			t.Fatal("the landing left a forward review in the outbox")
		}
		r.published(r.key)
		reviewer.silent(liveSettle)
		heard, refused := r.heardOn(r.key), r.refusalsOn(r.key)
		if heard[claim.RoleReviewer] != r.heard[claim.RoleReviewer] || refused[claim.RoleReviewer] != r.refused[claim.RoleReviewer] {
			t.Fatalf("the landing sent the reviewer %d messages and refused %d publishes, want neither",
				heard[claim.RoleReviewer]-r.heard[claim.RoleReviewer], refused[claim.RoleReviewer]-r.refused[claim.RoleReviewer])
		}
		for _, line := range r.mergeForwardsLogged(r.key) {
			if line.Attrs["step"] == "review" {
				t.Fatalf("the landing queued a review request: %s %+v", line.Message, line.Attrs)
			}
		}
		if got := r.issue(r.key); got.Phase != landing || got.PullRequest == nil || got.PullRequest.Head != afterMergeHead {
			t.Fatalf("after the landing the issue is %+v, want %s at %s", got, landing, afterMergeHead)
		}
		r.note("read back: the forward merge landed in %s at %s; the reviewer's live connection and role topic took nothing, and no review request was logged", landing, afterMergeHead)
	})

	r.step("step4-the-next-decision-names-the-merged-head", func() {
		if landing == phase.Accepting {
			r.publishSettlementOf(r.number, afterMergeHead, 1, []string{conflictRequiredCheck}, nil)
			told := r.awaitHeard(claim.RoleArchitect, 1, testwait.Remaining(t))
			var settlement string
			for _, message := range told {
				if strings.Contains(message.Message, fmt.Sprintf("Pull request %s#%d:", liveRepo, r.number)) && strings.Contains(message.Message, afterMergeHead) {
					settlement = message.Message
				}
			}
			if settlement == "" {
				t.Fatalf("the architect took %+v, want the settlement naming merged head %s", told, afterMergeHead)
			}
			r.note("read back: the architect's role topic took the settlement at the merged head — %s", settlement)
			signOff()
		}
		rating, reason := 4, "The plan fit the work."
		if status, failure := r.imp.completeWith(api.HandoffCompleteRequest{Summary: "retro complete", Commit: afterMergeHead,
			PlanRating: &rating, PlanReason: &reason}); status != http.StatusOK {
			t.Fatalf("retro completion = %d %+v, want 200", status, failure)
		}
		r.imp.endTurn()
		r.waitFor("the issue in merging", func(got api.Issue) bool { return got.Phase == phase.Merging })
		r.merger = r.claimant(claim.RoleMerger, "ses_merger")
		task := r.merger.takeTask("Phase: merging")
		if _, _, namesHead := strings.Cut(task.Message, " Head "+afterMergeHead+" is a merge of "); !namesHead {
			t.Fatalf("the merger's task = %q, want it to name merged head %s", task.Message, afterMergeHead)
		}
		r.note("read back: after retro, the merger's start task names the merged head — %s", task.Message)
		r.published(r.key)
		reviewer.silent(liveSettle)
		if heard := r.heardOn(r.key); heard[claim.RoleReviewer] != r.heard[claim.RoleReviewer] {
			t.Fatalf("the reviewer took %d messages after its approval, want none", heard[claim.RoleReviewer]-r.heard[claim.RoleReviewer])
		}
	})
}
