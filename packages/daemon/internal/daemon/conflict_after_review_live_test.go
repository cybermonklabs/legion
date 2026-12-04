//go:build e2e

// These proofs land an implementer's outstanding forward merge after the reviewer's approval,
// in accepting and in retro. They drive the whole daemon through its HTTP routes, worker stream
// and GitHub envelopes, using conflictLive's PostgreSQL, broker and external-service stand-ins.
// Restoring a review request in mergeForwardLanded fails both proofs; a merger's task that does not
// name the landed merge (its landed and merged_forward fields) fails the retro proof. No workflow
// transition is called directly.
package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testfield"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

const (
	afterReviewHead = "1111111111111111111111111111111111111111"
	afterMergeHead  = "2222222222222222222222222222222222222222"
)

func TestAForwardMergeInAcceptingAsksNoReviewLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	forwardMergeAfterReviewLive(t, phase.Accepting)
}

func TestAForwardMergeInRetroAsksNoReviewLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	forwardMergeAfterReviewLive(t, phase.Retro)
}

func forwardMergeAfterReviewLive(t *testing.T, landing phase.Phase) {
	t.Helper()
	r := &conflictMergerLive{conflictLive: conflictLive{liveIssueProof: newLiveIssueProof(t,
		"scripts/e2e/conflict-"+string(landing)+".sh", conflictBase, "a forward merge after the reviewer's approval")}}
	r.serveGitHub(&liveGitHub{sha: afterReviewHead, also: conflictRulesFor(conflictBase, false), reportEmptyChecks: true})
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
		r.imp.takePhaseTask(phase.Retro)
		r.note("read back: the architect signed off and the implementer took its retro task")
	}

	r.step("step1-the-implementer-and-tester-finish-and-the-reviewer-starts", func() {
		r.arch = r.claimant(claim.RoleArchitect, "ses_architect")
		r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
		r.imp.startTurn("")
		if status, failure := r.imp.complete("implemented", afterReviewHead, "", r.imp.handoff("implement")); status != http.StatusOK {
			t.Fatalf("implementer's completion = %d %+v, want 200", status, failure)
		}
		r.imp.endTurn()
		r.waitFor("the issue in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })
		tester := r.claimant(claim.RoleTester, "ses_tester")
		tester.takePhaseTask(phase.Testing)
		if status, failure := tester.complete("tested", afterReviewHead, "pass", tester.handoff("test")); status != http.StatusOK {
			t.Fatalf("tester's completion = %d %+v, want 200", status, failure)
		}
		tester.endTurn()
		r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
		reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
		reviewer.takePhaseTask(phase.Reviewing)
		r.published(r.key)
		r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
		r.note("read back: %s is reviewing at %s; the reviewer's registered connection is working", r.key, afterReviewHead)
	})

	r.step("step2-the-technical-review-requests-a-forward-merge-before-the-approval", func() {
		r.github.conflicts(true)
		r.publishBasePush()
		bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
		first := r.awaitLogged(conflictFirstReadLine, r.key, bound)
		second := r.awaitLogged(conflictSecondReadLine, r.key, bound)
		r.awaitLogged(conflictNoMergeLine, r.key, bound)
		r.awaitHeard(claim.RoleReviewer, 1, bound)
		r.published(r.key)
		r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
		if pr := r.pullRequestOf(r.key); pr.MergeForward != nil {
			t.Fatalf("the active review has a merge request before its technical handoff: %+v", pr.MergeForward)
		}
		status, failure := reviewer.complete("technical review finished; required CI cannot run", afterReviewHead, "", reviewer.handoff("review"))
		if status != http.StatusOK {
			t.Fatalf("reviewer's technical completion = %d %+v, want 200", status, failure)
		}
		bound = testwait.Bounded(t, time.Minute, time.Second)
		asked := r.awaitLogged(conflictAskedLine, r.key, bound)
		if asked.Attrs["phase"] != string(phase.Reviewing) || asked.Attrs["why"] != string(record.ConflictCheckNotGreen) {
			t.Fatalf("the conflict asked %+v, want reviewing with its required check not green", asked.Attrs)
		}
		r.awaitHeard(claim.RoleImplementer, 1, bound)
		r.awaitHeard(claim.RoleReviewer, 1, bound)
		r.note("read back: the second read ran %s after the first; after the technical handoff the implementer took the ask and the reviewer took its hold", second.at.Sub(first.at).Round(time.Second))
		reviewer.endTurn()
		r.publishReviewAs(r.number, "approved", afterReviewHead, legionFooter(reviewer.session, afterReviewHead), 1, 1)
		r.waitFor("the approval moving the issue to accepting", func(got api.Issue) bool { return got.Phase == phase.Accepting })
		r.note("read back: the review App's approval of %s moved %s to accepting before the implementer's merge landed", afterReviewHead, r.key)
		if landing == phase.Retro {
			signOff()
		}
		r.published(r.key)
		r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	})

	r.step("step3-the-forward-merge-lands-in-"+string(landing)+"-with-no-review", func() {
		r.github.conflicts(false)
		r.pushAs(afterReviewHead, afterMergeHead, "Merge branch '"+conflictBase+"'", implementerLogin)
		logged := r.awaitLogged("workflow: the merge forward landed", r.key, testwait.Remaining(t))
		if logged.Attrs["phase"] != string(landing) || logged.Attrs["landed"] != afterMergeHead {
			t.Fatalf("the landing logged %+v, want %s at %s", logged.Attrs, landing, afterMergeHead)
		}
		if pr := r.pullRequestOf(r.key); pr.MergeForward == nil || pr.MergeForward.Landed != afterMergeHead || pr.MergeForward.Asked() != claim.RoleImplementer {
			t.Fatalf("the pull request holds %+v, want the implementer's merge landed at %s", pr.MergeForward, afterMergeHead)
		}
		r.published(r.key)
		reviewer.silent(liveSettle)
		heard, refused := r.heardOn(r.key), r.refusalsOn(r.key)
		if heard[claim.RoleReviewer] != r.heard[claim.RoleReviewer] || refused[claim.RoleReviewer] != r.refused[claim.RoleReviewer] {
			t.Fatalf("the landing sent the reviewer %d messages and refused %d publishes, want neither",
				heard[claim.RoleReviewer]-r.heard[claim.RoleReviewer], refused[claim.RoleReviewer]-r.refused[claim.RoleReviewer])
		}
		for _, line := range r.logged.matching(func(line loggedRecord) bool {
			return strings.HasPrefix(line.Message, "outbox merge-forward message") && line.Attrs["issue"] == r.key && line.Attrs["role"] == string(claim.RoleReviewer)
		}) {
			if line.Attrs["step"] == string(record.MergeForwardReview) {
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
			wantPR := texts.PullRequestRef(liveRepo, r.number)
			wantSummary := noticeSummary(texts.CISettled, r.key)
			var settlement string
			for _, message := range told {
				if message.Message != wantSummary {
					continue
				}
				var settled texts.CISettledRecord
				if err := json.Unmarshal([]byte(message.Payload), &settled); err != nil {
					t.Fatalf("decode the architect's ci-settled message %q: %v", message.Payload, err)
				}
				if settled.Kind == texts.CISettled && settled.PullRequest == wantPR && settled.Head == afterMergeHead {
					settlement = message.Message + ": " + message.Payload
				}
			}
			if settlement == "" {
				t.Fatalf("the architect took %+v, want %q naming pull_request %s and merged head %s", told, wantSummary, wantPR, afterMergeHead)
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
		task := r.merger.takePhaseTask(phase.Merging)
		fieldsEnd, blocks := texts.FirstRecord(task.Message)
		fields := testfield.Fields(task.Message[:fieldsEnd])
		wantPR := texts.PullRequestRef(liveRepo, r.number)
		// Of the merging task's fields the check can fail on merged_forward, landed, handoff_commit,
		// the pull request and the branch, besides the record's kind, issue and phase, and it fails
		// on a block and on anything after the record. It reads none of the fields of a rejected
		// review or a stuck round (reviewed_head, review_id, stuck_round, ends_round, set_aside):
		// the workflow sets them only for those moves (workflow.PhaseAssignment), and a merging
		// task queued at the retro's completion is neither, so no clause on them could fail.
		if fields["kind"] != string(texts.PhaseAssignment) || fields["issue"] != r.key ||
			fields["phase"] != string(phase.Merging) || fields["branch"] != claim.IssueBranch(r.key) ||
			fields["handoff_commit"] != afterMergeHead || fields["pull_request"] != wantPR ||
			fields["merged_forward"] != conflictBase || fields["landed"] != afterMergeHead ||
			len(blocks) != 0 || fieldsEnd != len(task.Message) {
			t.Fatalf("the merger's task = %q (fields %v), want a %s record for %s on %s with merged_forward %s, landed %s, handoff_commit %s, and no trailing text or blocks",
				task.Message, fields, texts.PhaseAssignment, r.key, wantPR, conflictBase, afterMergeHead, afterMergeHead)
		}
		r.note("read back: after retro, the merger's start task names the merged head as landed and the base it merged — %s", task.Message)
		r.published(r.key)
		reviewer.silent(liveSettle)
		if heard := r.heardOn(r.key); heard[claim.RoleReviewer] != r.heard[claim.RoleReviewer] {
			t.Fatalf("the reviewer took %d messages after its approval, want none", heard[claim.RoleReviewer]-r.heard[claim.RoleReviewer])
		}
	})
}
