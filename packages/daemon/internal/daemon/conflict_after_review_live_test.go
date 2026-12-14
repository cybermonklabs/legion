//go:build e2e

// These proofs land an implementer's outstanding forward merge after the reviewer's approval,
// in accepting and in retro. They drive the whole daemon through its HTTP routes, worker stream
// and GitHub envelopes, using conflictLive's PostgreSQL, broker and external-service stand-ins.
// Restoring a review request in mergeForwardLanded fails both proofs. No workflow transition is
// called directly.
// Each proof also reads the daemon's lines of its conflict decisions (decision_lines_live_test.go):
// one conflict rule line for each evaluation, each held to its keys - the confirming read's in
// reviewing and each read's after the reviewer's technical handoff among them - and the conflict
// state at each move.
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
		r.wantMoveEntry(phase.Accepting, phase.Retro, claim.RoleImplementer)
		r.imp.takeTask("Phase: retro")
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
		r.wantMoveEntry(phase.Implementing, phase.Testing, claim.RoleTester)
		tester := r.claimant(claim.RoleTester, "ses_tester")
		tester.takeTask("Phase: testing")
		if status, failure := tester.complete("tested", afterReviewHead, "pass", tester.handoff("test")); status != http.StatusOK {
			t.Fatalf("tester's completion = %d %+v, want 200", status, failure)
		}
		tester.endTurn()
		r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
		r.wantMoveEntry(phase.Testing, phase.Reviewing, claim.RoleReviewer)
		reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
		reviewer.takeTask("Phase: reviewing")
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
		confirmed, _ := r.oneRuleLinePerEvaluation(0)
		if len(confirmed) == 0 {
			t.Fatalf("the daemon wrote no conflict rule line for %s by the confirming read, want the confirming read's", r.key)
		}
		beforeHandoff, _ := r.settledRecord()
		reviewing := reviewerRow(beforeHandoff.phases)
		for _, eval := range confirmed {
			r.wantReadRule("the conflict rule at a read in reviewing before the technical handoff", eval, beforeHandoff,
				readRuleWant{reviewer: reviewing, why: "none"})
		}
		handedOff := r.mark()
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
		// The technical handoff owes two reads of the merge state, made at once: the read of the
		// pull request a recorded handoff makes (readHandedOff), and the read a technical review at
		// a confirmed conflict owes (askMergeState). The record is read once both are logged.
		r.readsSince(handedOff, 2, "the reads of "+r.key+"'s merge state the reviewer's technical handoff owes")
		afterHandoff, _ := r.settledRecord()
		reviewed := reviewerRow(afterHandoff.phases)
		if reviewed == nil || reviewed.HandoffCommit != afterReviewHead || reviewed.HandoffRecord == "" {
			t.Fatalf("the reviewer's phases row is %+v, want its technical handoff at %s", reviewed, afterReviewHead)
		}
		evaluations, _ := r.oneRuleLinePerEvaluation(0)
		var handedOver []readRule
		for _, eval := range evaluations {
			if eval.read.at >= handedOff {
				handedOver = append(handedOver, eval)
			}
		}
		if len(handedOver) == 0 {
			t.Fatalf("the daemon wrote no conflict rule line for a read of %s after the reviewer's technical handoff", r.key)
		}
		// The technical handoff at the conflicting head left the reviewer's decision waiting for a
		// decisive read of the merge state: its deferred notice, naming that handoff at that head on
		// the pull request. The read that evaluates the rule first consumes the wait after the
		// evaluation, in its own transaction (finishDeferredReview), so the row read after it holds
		// none.
		if reviewed.Decision != nil && reviewed.Decision.DeferredStuck != nil {
			t.Fatalf("the reviewer's phases row still holds the deferred notice %+v after the read that evaluated the rule", reviewed.Decision.DeferredStuck)
		}
		decision := record.ReviewDecision{}
		if reviewing != nil && reviewing.Decision != nil {
			decision = *reviewing.Decision
		}
		decision.DeferredStuck = &record.DeferredReviewStuck{Repo: afterHandoff.pr.Repo, Number: afterHandoff.pr.Number, Head: afterReviewHead,
			HandoffRecord: reviewed.HandoffRecord, HandoffVersion: reviewed.HandoffVersion}
		evaluated := *reviewed
		evaluated.Decision = &decision
		why := fmt.Sprint(asked.Attrs["why"])
		r.wantReadRule("the conflict rule at the first read after the reviewer's technical handoff", handedOver[0], afterHandoff,
			readRuleWant{reviewer: &evaluated, mergeForward: beforeHandoff.pr.MergeForward, why: why})
		// A later read evaluates the rule on what the first one's transaction left, the record read
		// back after both: the implementer's ask, which no read asks again for the same head, and the
		// reviewer's row with the wait consumed, which nothing writes again before that read of the
		// record. The inputs it reads are the first's otherwise, so its answer is the ask's reason.
		for _, eval := range handedOver[1:] {
			r.wantReadRule("the conflict rule at a later read after the reviewer's technical handoff", eval, afterHandoff,
				readRuleWant{reviewer: reviewed, mergeForward: afterHandoff.pr.MergeForward, why: why})
		}
		r.note("read back: the second read ran %s after the first; after the technical handoff the implementer took the ask and the reviewer took its hold, and %d read(s) evaluated the rule",
			second.at.Sub(first.at).Round(time.Second), len(handedOver))
		reviewer.endTurn()
		r.publishReviewAs(r.number, "approved", afterReviewHead, legionFooter(reviewer.session, afterReviewHead), 1, 1)
		r.waitFor("the approval moving the issue to accepting", func(got api.Issue) bool { return got.Phase == phase.Accepting })
		r.note("read back: the review App's approval of %s moved %s to accepting before the implementer's merge landed", afterReviewHead, r.key)
		accepted := r.wantMoveEntry(phase.Reviewing, phase.Accepting, "")
		if m := accepted.pr.MergeForward; m == nil || m.Asked() != claim.RoleImplementer || m.Landed != "" {
			t.Fatalf("the record of #%d holds merge forward %+v at the move into accepting, want the implementer's ask, not landed yet", r.number, accepted.pr.MergeForward)
		}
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
		merging := r.wantMoveEntry(phase.Retro, phase.Merging, claim.RoleMerger)
		if m := merging.pr.MergeForward; m == nil || m.Asked() != claim.RoleImplementer || m.Landed != afterMergeHead {
			t.Fatalf("the record of #%d holds merge forward %+v at the move into merging, want the implementer's, landed at %s", r.number, merging.pr.MergeForward, afterMergeHead)
		}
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
		// Every move after the ask entered a phase where the implementer still owed it, or followed
		// the landing that moved the head off the conflicting one, so no entry evaluated the rule.
		// Step 2 held the line of each read that did.
		r.oneRuleLinePerEvaluation(0)
		r.everyRuleLineHeld()
		r.wantOneEntryPerMove()
	})
}
