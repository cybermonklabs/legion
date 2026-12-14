//go:build e2e

// The live proofs of an approval carried across a merge of the base (INFRA-3570 L24 and L25). The
// review App approves head H of the issue's pull request, and the branch then takes a push of M, a
// merge of main into H that resolved a conflict, while the issue stands in reviewing, in accepting
// or in retro. Dispatch's forward-merge read of H to M on main answers base_merges_only, and the
// approval of H stands at M: the daemon asks no review, sends the reviewer nothing and asks nobody
// to merge the base. The checks the base requires run again at M. In reviewing the round waits for
// them, and the issue leaves reviewing only once GitHub answers M clean after CI settled there.
// Past the review the merger is told M's settlement, and merges M then. Each proof drives the
// whole daemon through its HTTP routes, worker stream and GitHub envelopes on conflictLive's
// harness, and calls no workflow transition directly.
//
// scripts/e2e/conflict-reviewing.sh, conflict-accepting.sh and conflict-retro.sh run one proof
// each. Their controls build the driver from a scratch copy with one rule of the daemon changed
// (scripts/e2e/scratch-world/mutate.mjs). An approval that stands at its own head alone
// (approval-exact-head) fails every landing at approval-stands-at-the-merge. A carried approval
// that ends the round without waiting for M's checks (carry-ignores-checks) fails the reviewing
// landing at waits-for-the-merges-checks. In accepting and retro no step of the daemon reads the
// carry of the issue's own pull request or M's checks, so there the first control fails at the
// daemon's rule read over the stored record (classify.ApprovalStands), and the second has no line
// to fail at.
package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	afterReviewHead = "1111111111111111111111111111111111111111"
	afterMergeHead  = "2222222222222222222222222222222222222222"
)

func TestAForwardMergeInReviewingWaitsForItsChecksLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	forwardMergeAfterReviewLive(t, phase.Reviewing)
}

func TestAForwardMergeInAcceptingAsksNoReviewLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	forwardMergeAfterReviewLive(t, phase.Accepting)
}

func TestAForwardMergeInRetroAsksNoReviewLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	forwardMergeAfterReviewLive(t, phase.Retro)
}

// carryLive is one run of the proof: conflictMergerLive's roles and reads, the steps it runs
// (labelledSteps), the reviewer, the phase the merge of the base lands in, and how many messages
// each role topic of the issue had taken once the approval's own messages were out.
type carryLive struct {
	conflictMergerLive
	labelledSteps
	reviewer *liveClaimant
	landing  phase.Phase
	approved map[claim.Role]int
}

func forwardMergeAfterReviewLive(t *testing.T, landing phase.Phase) {
	t.Helper()
	r := &carryLive{conflictMergerLive: conflictMergerLive{conflictLive: conflictLive{liveIssueProof: newLiveIssueProof(t,
		"scripts/e2e/conflict-"+string(landing)+".sh", conflictBase, "a merge of the base after the reviewer's approval")}},
		labelledSteps: labelledSteps{test: t}, landing: landing}
	r.serveGitHub(&liveGitHub{sha: afterReviewHead, also: conflictRulesFor(conflictBase, false)})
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
	steps := []string{
		"step1-the-implementer-and-tester-finish-and-the-reviewer-starts",
		"step2-the-review-approves-the-head",
		"step3-a-merge-of-main-lands-in-" + string(landing),
	}
	runs := []func(){r.reviewerStarts, r.approve, r.mergeLands}
	if landing == phase.Reviewing {
		steps = append(steps, "step4-the-round-ends-once-the-merges-checks-pass")
		runs = append(runs, r.roundEndsAtTheChecks)
	}
	steps = append(steps, fmt.Sprintf("step%d-the-merger-merges-the-merge-once-its-checks-pass", len(steps)+1))
	runs = append(runs, r.mergerMerges)
	for i, name := range steps {
		if !r.run(name, runs[i]) {
			return
		}
	}
}

func (r *carryLive) reviewerStarts() {
	t := r.t
	r.arch = r.claimant(claim.RoleArchitect, "ses_architect")
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.startTurn("")
	if status, failure := r.imp.complete("implemented", afterReviewHead, "", r.imp.handoff("implement")); status != http.StatusOK {
		t.Fatalf("implementer's completion = %d %+v, want 200", status, failure)
	}
	r.imp.endTurn()
	r.waitFor("the issue in testing", func(got api.Issue) bool { return got.Phase == phase.Testing })
	tester := r.claimant(claim.RoleTester, "ses_tester")
	tester.takeTask("Phase: testing")
	if status, failure := tester.complete("tested", afterReviewHead, "pass", tester.handoff("test")); status != http.StatusOK {
		t.Fatalf("tester's completion = %d %+v, want 200", status, failure)
	}
	tester.endTurn()
	r.waitFor("the issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
	r.reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
	r.reviewer.takeTask("Phase: reviewing")
	r.note("read back: %s is reviewing at %s; the reviewer's registered connection is working", r.key, afterReviewHead)
}

// approve has the reviewer complete its technical review of H and the review App approve H. In
// reviewing the merge lands while H's required check still runs, so the round waits on GitHub's
// answer for H; elsewhere H's check passed and GitHub answers H clean, so the approval moves the
// issue to accepting, and for retro the architect signs off.
func (r *carryLive) approve() {
	t := r.t
	if r.landing == phase.Reviewing {
		r.github.answers("blocked", true)
	} else {
		r.github.answers("clean", false)
		r.publishSettlementOf(r.number, afterReviewHead, 1, []string{conflictRequiredCheck}, nil)
		r.note("drove CI's settlement of #%d at %s: %s passed, and GitHub answers the head clean", r.number, afterReviewHead, conflictRequiredCheck)
	}
	if status, failure := r.reviewer.complete("technical review finished", afterReviewHead, "", r.reviewer.handoff("review")); status != http.StatusOK {
		t.Fatalf("reviewer's technical completion = %d %+v, want 200", status, failure)
	}
	r.reviewer.endTurn()
	r.publishReviewAs(r.number, "approved", afterReviewHead, legionFooter(r.reviewer.session, afterReviewHead), 1, 1)
	if r.landing == phase.Reviewing {
		r.holds("the-round-waits-on-the-approved-head", "the round's wait on GitHub's answer for "+afterReviewHead, func() bool {
			wait := r.issue(r.key).MergeWait
			return wait != nil && wait.WaitsOn == afterReviewHead
		})
		r.note("read back: the review App's approval of %s stands, and the round waits on GitHub's answer for it while %s runs", afterReviewHead, conflictRequiredCheck)
	} else {
		r.waitFor("the approval moving the issue to accepting", func(got api.Issue) bool { return got.Phase == phase.Accepting })
		r.note("read back: the review App's approval of %s moved %s to accepting", afterReviewHead, r.key)
		if r.landing == phase.Retro {
			r.signOff()
		}
	}
	r.published(r.key)
	r.approved = r.heardOn(r.key)
}

// signOff has the architect sign the issue off in a turn of its own, which moves it to retro, and
// the implementer take its retro task.
func (r *carryLive) signOff() {
	t := r.t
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

// mergeLands pushes M, the implement App's merge of main into H, with GitHub answering M blocked
// while its required check runs, and holds Dispatch's forward-merge read until the step has read
// the wait the pending read makes. Then the read answers base_merges_only.
func (r *carryLive) mergeLands() {
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	r.github.answers("blocked", true)
	release := r.board.holdForwardMerges()
	r.board.answerForwardMerge(conflictBase, afterReviewHead, afterMergeHead, dispatch.ForwardMergeAnswer{Read: true, Base: liveBaseSHA,
		From: afterReviewHead, To: afterMergeHead, BaseMergesOnly: true, ConflictMerges: []string{afterMergeHead}})
	r.pushAs(afterReviewHead, afterMergeHead, "Merge branch '"+conflictBase+"' into "+claim.IssueBranch(r.key), implementerLogin)
	r.note("drove the push of %s, a merge of %s into %s that resolved a conflict, and GitHub's synchronize; GitHub answers it blocked while %s runs",
		afterMergeHead, conflictBase, afterReviewHead, conflictRequiredCheck)

	var read *record.ForwardRead
	r.holds("read-pending", "the record's read of the merge from "+afterReviewHead, func() bool {
		read = classify.ForwardReadOf(r.pullRequestOf(r.key), afterReviewHead)
		return read != nil
	})
	if read.Answer != nil {
		r.fail("read-pending", "the read of the merge holds the answer %+v while Dispatch holds the read", read.Answer)
	}
	r.published(r.key)
	r.reviewer.silent(liveSettle)
	r.quiet("pending-read-waits")
	if got := r.issue(r.key).Phase; got != r.landing {
		r.fail("pending-read-waits", "%s stands in %s while the read is on its way, want %s", r.key, got, r.landing)
	}
	r.note("read back: while Dispatch's read of %s..%s on %s was on its way %s stayed in %s, and the reviewer and the architect were told nothing",
		afterReviewHead, afterMergeHead, conflictBase, r.key, r.landing)

	release()
	r.holds("answer-recorded", "the record's answer of the read", func() bool {
		read = classify.ForwardReadOf(r.pullRequestOf(r.key), afterReviewHead)
		return read != nil && read.Answer != nil
	})
	if asked := r.board.forwardMergesRead(); !slices.Contains(asked, forwardMergeKey(conflictBase, afterReviewHead, afterMergeHead)) {
		r.fail("answer-recorded", "Dispatch answered the forward-merge reads %v, want the read of %s", asked, forwardMergeKey(conflictBase, afterReviewHead, afterMergeHead))
	}
	moves := "moves-nothing"
	if r.landing == phase.Reviewing {
		moves = "waits-for-the-merges-checks"
	}
	if got := r.issue(r.key).Phase; got != r.landing {
		r.fail(moves, "%s stands in %s once Dispatch answered, want %s: %s's check still runs", r.key, got, r.landing, afterMergeHead)
	}
	r.published(r.key)
	r.reviewer.silent(liveSettle)
	r.quiet("approval-stands-at-the-merge")
	if !classify.ApprovalStands(r.pullRequestOf(r.key), afterReviewHead) {
		r.fail("approval-stands-at-the-merge", "the approval of %s does not stand at %s after Dispatch's answer %+v", afterReviewHead, afterMergeHead, read.Answer)
	}
	r.noReviewAsked()
	r.note("read back: Dispatch answered base_merges_only for %s; the approval of %s stands at %s, %s is still in %s, and nobody was asked for a review or a merge of the base",
		forwardMergeKey(conflictBase, afterReviewHead, afterMergeHead), afterReviewHead, afterMergeHead, r.key, r.landing)
}

// quiet fails the step at assertion where the reviewer's role topic took or refused a message
// since the baseline, or the architect was told the review round is stuck.
func (r *carryLive) quiet(assertion string) {
	r.t.Helper()
	heard, refused := r.heardOn(r.key), r.refusalsOn(r.key)
	if heard[claim.RoleReviewer] != r.heard[claim.RoleReviewer] || refused[claim.RoleReviewer] != r.refused[claim.RoleReviewer] {
		r.fail(assertion, "the reviewer's role topic took %d messages and refused %d since the merge, want none",
			heard[claim.RoleReviewer]-r.heard[claim.RoleReviewer], refused[claim.RoleReviewer]-r.refused[claim.RoleReviewer])
	}
	for _, notice := range r.architectNoticesSince() {
		if notice.Kind == "review-stuck" {
			r.fail(assertion, "the architect was told the round is stuck: %s", notice.Reason)
		}
	}
}

// noReviewAsked fails the step where the daemon logged a merge-forward message asking the reviewer
// to review, or asked any role to merge the base forward.
func (r *carryLive) noReviewAsked() {
	r.t.Helper()
	for _, line := range r.mergeForwardsLogged(r.key) {
		if line.Attrs["step"] == string(record.MergeForwardReview) {
			r.fail("no-review-asked", "the daemon logged a review request: %s %+v", line.Message, line.Attrs)
		}
	}
	if asked := r.loggedFor(conflictAskedLine, r.key); len(asked) != 0 {
		r.fail("no-review-asked", "the daemon logged %q with %+v, want nobody asked to merge the base", asked[0].Message, asked[0].Attrs)
	}
}

// roundEndsAtTheChecks holds the reviewing round on M while GitHub answers it blocked with its
// check running, then has CI settle the check passed and GitHub answer M clean, which ends it.
func (r *carryLive) roundEndsAtTheChecks() {
	r.holds("waits-for-the-merges-checks", "the round's wait on GitHub's answer for "+afterMergeHead, func() bool {
		wait := r.issue(r.key).MergeWait
		return wait != nil && wait.WaitsOn == afterMergeHead
	})
	time.Sleep(liveSettle)
	if got := r.issue(r.key); got.Phase != phase.Reviewing || got.MergeWait == nil || got.MergeWait.WaitsOn != afterMergeHead {
		r.fail("waits-for-the-merges-checks", "%s stands in %s waiting on %+v, want reviewing waiting on %s", r.key, got.Phase, got.MergeWait, afterMergeHead)
	}
	r.note("read back over %s: the round waits on GitHub's answer for %s while its check runs", liveSettle, afterMergeHead)
	r.github.answers("clean", false)
	r.publishSettlementOf(r.number, afterMergeHead, 2, []string{conflictRequiredCheck}, nil)
	r.note("drove CI's settlement of #%d at %s: %s passed, and GitHub answers the head clean", r.number, afterMergeHead, conflictRequiredCheck)
	r.holds("ends-at-the-merges-checks", "the approval moving the issue to accepting", func() bool { return r.issue(r.key).Phase == phase.Accepting })
	r.note("read back: the approval of %s carried to %s ended the round once %s passed there", afterReviewHead, afterMergeHead, conflictRequiredCheck)
}

// mergerMerges brings the issue to merging and has the merger merge M. Where M's check still runs,
// the merger is told nothing until CI settles it, and the merger merges once told it passed.
func (r *carryLive) mergerMerges() {
	t := r.t
	if r.landing != phase.Retro {
		r.signOff()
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
	if !strings.Contains(task.Message, "Handoff commit: "+afterMergeHead+".") {
		r.fail("merger-task-names-the-merge", "the merger's task = %q, want it to name %s", task.Message, afterMergeHead)
	}
	r.note("read back: the merger's task names %s as the head retro completed at", afterMergeHead)
	if r.landing != phase.Reviewing {
		r.published(r.key)
		r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
		time.Sleep(liveSettle)
		if heard := r.heardOn(r.key); heard[claim.RoleMerger] != r.heard[claim.RoleMerger] {
			r.fail("merger-waits-for-the-merges-checks", "the merger's role topic took %d messages while %s's check runs, want none",
				heard[claim.RoleMerger]-r.heard[claim.RoleMerger], afterMergeHead)
		}
		r.note("read back over %s: while %s's check runs the merger's role topic took nothing", liveSettle, afterMergeHead)
		r.github.answers("clean", false)
		r.publishSettlementOf(r.number, afterMergeHead, 2, []string{conflictRequiredCheck}, nil)
		settled := fmt.Sprintf("Pull request %s#%d: CI settled at %s: %q succeeded.", liveRepo, r.number, afterMergeHead, conflictRequiredCheck)
		var told []listenerPublish
		r.holds("merger-told-the-merges-checks", "the merger's message of "+afterMergeHead+"'s settlement", func() bool {
			told = r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleMerger))[r.heard[claim.RoleMerger]:]
			return slices.ContainsFunc(told, func(m listenerPublish) bool { return strings.HasPrefix(m.Message, settled) })
		})
		r.note("read back: once CI settled %s, the merger's role topic took — %s", afterMergeHead, settled)
	}
	if pr := r.pullRequestOf(r.key); pr.HeadSHA != afterMergeHead || pr.State != record.PullRequestOpen {
		r.fail("merged-at-the-merge", "the pull request stands %s at %s before the merge, want open at %s", pr.State, pr.HeadSHA, afterMergeHead)
	}
	r.waitProcessed(r.publishMergeOf(r.number, r.key, afterMergeHead, conflictBase))
	r.note("drove the merger's merge: GitHub's merge of #%d at %s onto %s", r.number, afterMergeHead, conflictBase)
	r.holds("merged-at-the-merge", "the issue done", func() bool { return r.issue(r.key).Phase == phase.Done })
	r.published(r.key)
	// CI's settlement of a head reaches the worker of the phase it settles in, the reviewer in
	// reviewing among them, so the reviewer's topic may hold settlements and nothing else.
	settled := fmt.Sprintf("Pull request %s#%d: CI settled at ", liveRepo, r.number)
	for _, told := range r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleReviewer))[r.approved[claim.RoleReviewer]:] {
		if !strings.HasPrefix(told.Message, settled) {
			r.fail("no-review-asked", "the reviewer's role topic took %q after the approval, want nothing but CI's settlements", told.Message)
		}
	}
	r.noReviewAsked()
	r.note("read back: %s is done, merged at %s; the reviewer took nothing but CI's settlements after the approval, and nobody was asked for a review or a merge of the base", r.key, afterMergeHead)
}
