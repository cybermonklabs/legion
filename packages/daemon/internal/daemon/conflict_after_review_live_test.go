//go:build e2e

// The live proofs of an approval carried across a forward merge of main. The review App approves head H
// of the issue's pull request, then a merge of main into H lands while the issue is reviewing,
// accepting or in retro. The daemon judges the move from H to the merge by the merge's parents,
// which GitHub's stand-in answers (liveGitHub's commit, answerCommit and answerCompare): a merge of
// main's head into H is a forward merge, so the approval stays yes. In reviewing the round waits
// for the new head's checks. In accepting and retro a second, linked pull request also takes a
// merge of main: the merger's task must say its approval stands at that head. In those
// scenarios the daemon asks no review or merge of the base, and the merger merges both pull
// requests after the required check on the issue's own head passes. A separate accepting scenario
// confirms a conflict before the daemon asks the merger, and the merger resolves it in a real Git
// repository, whose commits GitHub's stand-in reads. GitHub and CI notifications are stand-ins.
//
// The controls remove approval carry, its wait for checks, or the post-review conflict guard.
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	afterReviewHead  = "1111111111111111111111111111111111111111"
	afterMergeHead   = "2222222222222222222222222222222222222222"
	linkedReviewHead = "3333333333333333333333333333333333333333"
	linkedMergeHead  = "4444444444444444444444444444444444444444"
)

func TestAForwardMergeInReviewingWaitsForItsChecksLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	forwardMergeAfterReviewLive(t, phase.Reviewing)
}

func TestAForwardMergeInAcceptingAsksNoReviewLive(t *testing.T) {
	// Not parallel: this proof shares the NATS stream and daemon log named by the live test environment.
	if t.Run("synthetic-carry", func(t *testing.T) { forwardMergeAfterReviewLive(t, phase.Accepting) }) {
		t.Run("real-git-conflict", realMergerResolvesConflictLive)
	}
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
	r.cfg.ControllerWakeInterval = 5 * time.Second
	r.serveGitHub(&liveGitHub{sha: afterReviewHead, also: conflictRulesFor(conflictBase, false)})
	r.github.mergeOfBase(afterMergeHead, afterReviewHead)
	r.seedImplementing(afterReviewHead)
	r.board.trackStatusWrites(r.key, 1)
	if landing != phase.Reviewing {
		r.seedLinkedPull()
	}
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

// seedLinkedPull keeps Dispatch's snapshots and the daemon's seed on the same linked pull request.
func (r *carryLive) seedLinkedPull() {
	number, branch := r.linkedNumber(), r.linkedBranch()
	row := linkedPullRow(r.key, liveRepo, number, branch, linkedReviewHead)
	row.MergeState = record.MergeStateClean
	seedLinks(r.t, r.st.Pool(), r.key, []record.PullRequestLink{{Issue: r.key, Repo: liveRepo, Number: number}}, row)
	r.serveLinkedDispatch()
	r.github.also[fmt.Sprintf("/pulls/%d", number)] = map[string]any{
		"number": number, "state": "open", "mergeable": true, "mergeable_state": "clean",
		"base": map[string]any{"ref": conflictBase, "sha": liveBaseSHA, "repo": map[string]string{"full_name": liveRepo}},
		"head": map[string]any{"ref": branch, "sha": linkedReviewHead, "repo": map[string]string{"full_name": liveRepo}},
	}
	r.github.also[fmt.Sprintf("/pulls/%d/reviews", number)] = []any{}
	r.github.mergeOfBase(linkedMergeHead, linkedReviewHead)
}

func (r *carryLive) serveLinkedDispatch() {
	links := []dispatch.IssueLink{{URL: fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, r.linkedNumber()), Kind: "url"}}
	var withLinks func(any)
	withLinks = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if value["key"] == r.key {
				value["external_links"] = links
			}
			for _, child := range value {
				withLinks(child)
			}
		case []any:
			for _, child := range value {
				withLinks(child)
			}
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if issueOfDispatchPath(req.URL.Path) != r.key {
			r.board.ServeHTTP(w, req)
			return
		}
		answer := httptest.NewRecorder()
		r.board.ServeHTTP(answer, req)
		for name, values := range answer.Header() {
			w.Header()[name] = values
		}
		if answer.Code != http.StatusOK {
			w.WriteHeader(answer.Code)
			_, _ = answer.Body.WriteTo(w)
			return
		}
		var body any
		decoder := json.NewDecoder(answer.Body)
		decoder.UseNumber()
		if err := decoder.Decode(&body); err != nil {
			r.t.Errorf("decode the linked issue's Dispatch answer: %v", err)
			http.Error(w, "invalid Dispatch answer", http.StatusInternalServerError)
			return
		}
		withLinks(body)
		if err := json.NewEncoder(w).Encode(body); err != nil && !clientGone(req, err) {
			r.t.Errorf("write the linked issue's Dispatch answer: %v", err)
		}
	}))
	r.t.Cleanup(server.Close)
	r.cfg.DispatchURL = server.URL
}

func (r *carryLive) linkedNumber() int    { return r.number + 1 }
func (r *carryLive) linkedBranch() string { return "fix/carry-" + r.key }

// linkedPull reads the row the daemon updated, not a classifier's answer.
func (r *carryLive) linkedPull() *record.PullRequest {
	var pr *record.PullRequest
	r.write("read the linked pull request", func(tx pgx.Tx) error {
		var err error
		pr, err = r.records.PullRequestByNumber(context.Background(), tx, liveRepo, r.linkedNumber())
		return err
	})
	return pr
}

// publishLinkedPull sends the linked pull request's GitHub lifecycle event through intake.
func (r *carryLive) publishLinkedPull(action, head string) {
	fields := map[string]string{
		"kind": "pr", "action": action, "repo": liveRepo, "number": strconv.Itoa(r.linkedNumber()),
		"head_ref": r.linkedBranch(), "head_repo": liveRepo, "base_ref": conflictBase, "head_sha": head,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	}
	if action == "synchronize" {
		fields["before"], fields["sender"] = linkedReviewHead, implementerLogin
	} else {
		fields["merged"], fields["merge_commit_sha"] = "true", "merge-"+head
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatalf("encode linked pull request event: %v", err)
	}
	subject := fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), r.linkedNumber())
	r.waitProcessed(r.publish(subject, "github", fmt.Sprintf("linked-%d-%s", r.linkedNumber(), action), string(payload)))
}

// linkedMergeLands drives a second merge through GitHub intake, which the daemon judges a forward
// merge from its parents (linkedReviewHead and main's head).
func (r *carryLive) linkedMergeLands() {
	r.github.mu.Lock()
	pull := r.github.also[fmt.Sprintf("/pulls/%d", r.linkedNumber())].(map[string]any)
	pull["head"] = map[string]any{"ref": r.linkedBranch(), "sha": linkedMergeHead, "repo": map[string]string{"full_name": liveRepo}}
	r.github.mu.Unlock()
	fields := map[string]string{
		"kind": "push", "repo": liveRepo, "ref": "refs/heads/" + r.linkedBranch(),
		"before": linkedReviewHead, "after": linkedMergeHead, "pusher": implementerLogin, "sender": implementerLogin,
		"changed_paths": "src/widget.go", "changed_paths_truncated": "false", "forced": "false", "commit_count": "1",
		"head_subject": "Merge branch '" + conflictBase + "' into " + r.linkedBranch(),
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatalf("encode linked push: %v", err)
	}
	subject := fmt.Sprintf("%s.push.branch.%s", r.githubSubjectPrefix(), r.linkedBranch())
	r.waitProcessed(r.publish(subject, "github", fmt.Sprintf("linked-%d-push", r.linkedNumber()), string(payload)))
	r.publishLinkedPull("synchronize", linkedMergeHead)
	r.holds("linked-answer-recorded", "the judgement of the linked pull request's move", func() bool {
		pr := r.linkedPull()
		if pr == nil || pr.HeadSHA != linkedMergeHead {
			return false
		}
		read := moveReadOf(*pr, linkedReviewHead, linkedMergeHead)
		return read != nil && read.Forward != nil && *read.Forward
	})
	if got := r.issue(r.key).Phase; got != r.landing {
		r.fail("linked-answer-recorded", "%s stands in %s after the linked merge, want %s", r.key, got, r.landing)
	}
	r.note("read back: the linked pull request's merge of %s was judged a forward merge from its parents in %s", conflictBase, r.landing)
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
	if r.landing != phase.Reviewing {
		r.publishReviewAs(r.linkedNumber(), "approved", linkedReviewHead, legionFooter(r.reviewer.session, linkedReviewHead), 1, 2)
		if pr := r.linkedPull(); pr == nil || pr.ReviewDecision == nil || pr.ReviewDecision.State != "approved" || pr.ReviewDecision.Head != linkedReviewHead {
			r.fail("linked-approval-recorded", "the linked pull request = %+v, want the review App's approval of %s", pr, linkedReviewHead)
		}
	}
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
// while its required check runs, and holds GitHub's read of M, the judgement's first read, until
// the step has read the wait the owed judgement makes. Then the read answers M's parents, H and
// main's head, which the daemon judges a forward merge.
func (r *carryLive) mergeLands() {
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
	r.github.answers("blocked", true)
	release := r.github.holdCommits()
	r.pushAs(afterReviewHead, afterMergeHead, "Merge branch '"+conflictBase+"' into "+claim.IssueBranch(r.key), implementerLogin)
	r.note("drove the push of %s, a merge of %s into %s that resolved a conflict, and GitHub's synchronize; GitHub answers it blocked while %s runs",
		afterMergeHead, conflictBase, afterReviewHead, conflictRequiredCheck)

	var read *record.MoveRead
	r.holds("read-pending", "the record's owed judgement of the move from "+afterReviewHead, func() bool {
		read = moveReadOf(r.pullRequestOf(r.key), afterReviewHead, afterMergeHead)
		return read != nil
	})
	if read.Forward != nil {
		r.fail("read-pending", "the move from %s to %s is judged %t while GitHub holds the read of its commit", afterReviewHead, afterMergeHead, *read.Forward)
	}
	// Every message of the issue the outbox held is published (published), so anything the daemon
	// sent the reviewer is on its connection now: the read waits only for frames on their way.
	r.published(r.key)
	r.reviewer.silent(readRigWait)
	r.quiet("pending-read-waits")
	if got := r.issue(r.key).Phase; got != r.landing {
		r.fail("pending-read-waits", "%s stands in %s while the read is on its way, want %s", r.key, got, r.landing)
	}
	r.note("read back: while GitHub's read of %s for the move from %s was held %s stayed in %s, and the reviewer and the architect were told nothing",
		afterMergeHead, afterReviewHead, r.key, r.landing)

	release()
	r.holds("answer-recorded", "the record's judgement of the move", func() bool {
		read = moveReadOf(r.pullRequestOf(r.key), afterReviewHead, afterMergeHead)
		return read != nil && read.Forward != nil
	})
	if !*read.Forward {
		r.fail("answer-recorded", "the move from %s to %s is judged no forward merge, want one: its parents are %s and main's head %s",
			afterReviewHead, afterMergeHead, afterReviewHead, liveBaseSHA)
	}
	commitRead, compareRead := "/commits/"+afterMergeHead, "/compare/"+conflictBase+"..."+liveBaseSHA
	if asked := r.github.movesRead(); !slices.Contains(asked, commitRead) || !slices.Contains(asked, compareRead) {
		r.fail("answer-recorded", "GitHub was asked %v for the move, want %s and %s", asked, commitRead, compareRead)
	}
	if got := r.issue(r.key).Phase; got != r.landing {
		if r.landing == phase.Reviewing {
			r.fail("waits-for-the-merges-checks", "%s stands in %s once the move was judged, want reviewing: %s's check still runs", r.key, got, afterMergeHead)
		}
		r.fail("approval-carries-past-review", "%s stands in %s once the move was judged, want %s: the approval of %s did not carry to %s",
			r.key, got, r.landing, afterReviewHead, afterMergeHead)
	}
	r.published(r.key)
	r.reviewer.silent(readRigWait)
	r.quiet("approval-stands-at-the-merge")
	if r.landing != phase.Reviewing {
		r.linkedMergeLands()
	}
	r.noReviewAsked()
	r.note("read back: the move %s..%s was judged a forward merge, %s is still in %s, and nobody was asked for a review or a merge of the base",
		afterReviewHead, afterMergeHead, r.key, r.landing)
}

// moveReadOf is pr's newest move read from before to sha, nil for none.
func moveReadOf(pr record.PullRequest, before, sha string) *record.MoveRead {
	for i := len(pr.MoveReads) - 1; i >= 0; i-- {
		if read := pr.MoveReads[i]; read.Before == before && read.SHA == sha {
			return &read
		}
	}
	return nil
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
// The round is read back once GitHub's answer for M is recorded and two controller turns have run
// since, so a round that ended at that answer, or at a turn, fails the read after the turns.
func (r *carryLive) roundEndsAtTheChecks() {
	r.holds("merge-state-read", "GitHub's answer for "+afterMergeHead+" recorded with its check running", func() bool {
		pr := r.pullRequestOf(r.key)
		return pr.HeadSHA == afterMergeHead && pr.MergeState != record.MergeStateUnread && pr.HeadChecks == record.HeadChecksRunning
	})
	ticks := controllerTicks(r.t, r.st.Pool())
	r.holds("merge-state-read", "two more processed controller ticks", func() bool {
		return controllerTicks(r.t, r.st.Pool()) >= ticks+2
	})
	if got := r.issue(r.key); got.Phase != phase.Reviewing || got.MergeWait == nil || got.MergeWait.WaitsOn != afterMergeHead {
		r.fail("waits-for-the-merges-checks", "%s stands in %s waiting on %+v, want reviewing waiting on %s", r.key, got.Phase, got.MergeWait, afterMergeHead)
	}
	// Every message the turns queued is published (published) before the reviewer's topic is read.
	r.published(r.key)
	r.quiet("waits-for-the-merges-checks")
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
	if r.landing != phase.Reviewing {
		want := fmt.Sprintf("%s#%d (linked on the issue; an approval stands at its head, so merge it too)", liveRepo, r.linkedNumber())
		if !strings.Contains(task.Message, want) {
			r.fail("merger-sees-linked-approval", "the merger's task = %q, want %q after the linked merge of the base", task.Message, want)
		}
		r.note("read back: the merger's task says the linked pull request's approval stands at its head")
	}
	r.note("read back: the merger's task names %s as the head retro completed at", afterMergeHead)
	if r.landing != phase.Reviewing {
		r.published(r.key)
		r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)
		ticks := controllerTicks(r.t, r.st.Pool())
		r.holds("merger-waits-for-the-merges-checks", "two more processed controller ticks", func() bool {
			return controllerTicks(r.t, r.st.Pool()) >= ticks+2
		})
		r.published(r.key)
		if heard := r.heardOn(r.key); heard[claim.RoleMerger] != r.heard[claim.RoleMerger] {
			r.fail("merger-waits-for-the-merges-checks", "the merger's role topic took %d messages while %s's check runs, want none",
				heard[claim.RoleMerger]-r.heard[claim.RoleMerger], afterMergeHead)
		}
		r.note("read back after two controller ticks: while %s's check runs the merger's role topic took nothing", afterMergeHead)
		r.github.answers("clean", false)
		r.publishSettlementOf(r.number, afterMergeHead, 2, []string{conflictRequiredCheck}, nil)
		settled := fmt.Sprintf("Pull request %s#%d: CI settled at %s.", liveRepo, r.number, afterMergeHead)
		var told []listenerPublish
		r.holds("merger-told-the-merges-checks", "the merger's message of "+afterMergeHead+"'s settlement", func() bool {
			told = r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleMerger))[r.heard[claim.RoleMerger]:]
			return slices.ContainsFunc(told, func(m listenerPublish) bool {
				return strings.HasPrefix(m.Message, settled) && strings.Contains(m.Message, fmt.Sprintf("%q succeeded", conflictRequiredCheck))
			})
		})
		r.note("read back: once CI settled %s, the merger's role topic took — %s", afterMergeHead, settled)
	}
	if pr := r.pullRequestOf(r.key); pr.HeadSHA != afterMergeHead || pr.State != record.PullRequestOpen {
		r.fail("merged-at-the-merge", "the pull request stands %s at %s before the merge, want open at %s", pr.State, pr.HeadSHA, afterMergeHead)
	}
	if r.landing != phase.Reviewing {
		r.github.mu.Lock()
		pull := r.github.also[fmt.Sprintf("/pulls/%d", r.linkedNumber())].(map[string]any)
		pull["state"], pull["merged"] = "closed", true
		r.github.mu.Unlock()
		r.publishLinkedPull("closed", linkedMergeHead)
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

// realMergerResolvesConflictLive uses the fake worker runtime but gives the merger a real Git
// workspace. The GitHub envelopes name the commits Git wrote and pushed to the bare origin.
func realMergerResolvesConflictLive(t *testing.T) {
	natsURL := os.Getenv(liveNATSURLEnv)
	if natsURL == "" {
		t.Skipf("%s is unset, so there is no broker to drive the daemon's intake through; scripts/e2e/conflict-accepting.sh starts a nats-server and sets it", liveNATSURLEnv)
	}
	// The preceding subtest already created the broker's stream; its daemon has stopped.
	proof := newLiveProofWith(t, natsURL, false, true)
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	issue := liveIssueProof{liveProof: proof, rt: fake.NewRuntime(), built: &built{},
		key: proof.cfg.Project + "-1", number: int(number) + 1, base: conflictBase, title: "a merger resolves a real base conflict"}
	r := &carryLive{conflictMergerLive: conflictMergerLive{conflictLive: conflictLive{liveIssueProof: issue}},
		labelledSteps: labelledSteps{test: t}, landing: phase.Accepting}
	dir := t.TempDir()
	origin, seed, merger := filepath.Join(dir, "origin.git"), filepath.Join(dir, "seed"), filepath.Join(dir, "merger")
	git := fixturegit.Isolated(t, dir).With(
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion@example.invalid",
		"GIT_ALLOW_PROTOCOL=file")
	git.Run(dir, fixturegit.InitBare(origin, conflictBase)...)
	git.Run(dir, fixturegit.InitWorkTree(seed, conflictBase)...)
	writeFile := func(work, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(work, "change.txt"), []byte(contents), 0o644); err != nil {
			t.Fatalf("write the Git fixture: %v", err)
		}
	}
	commit := func(work, contents, message string) string {
		t.Helper()
		writeFile(work, contents)
		git.Run(work, "git", "add", "change.txt")
		git.Run(work, "git", "commit", "--quiet", "-m", message)
		return strings.TrimSpace(git.Out(work, "git", "rev-parse", "HEAD"))
	}
	base := commit(seed, "value=base\n", "base")
	branch := claim.IssueBranch(r.key)
	git.Run(seed, "git", "switch", "--quiet", "-c", branch)
	head := commit(seed, "value=task\n", "task work")
	git.Run(seed, "git", "remote", "add", "origin", origin)
	git.Run(seed, "git", "push", "--quiet", "origin", conflictBase, branch)

	r.serveGitHub(&liveGitHub{sha: head, also: conflictRulesFor(conflictBase, true), origin: origin, git: git})
	r.seedImplementing(head)
	r.write("the plan with a step after acceptance", func(tx pgx.Tx) error {
		version := record.PlanVersion{Issue: r.key, Generation: 1, Version: 1, ArtifactID: "plan-" + r.key,
			Source: record.PlanSourceOwner, GivenBy: r.token(claim.RoleArchitect), GivenAt: time.Now()}
		task := record.PlanTask{Issue: r.key, Generation: 1, Task: "default", PlanVersion: 1, BlockText: "Build the change.",
			State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
		steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
			{Issue: r.key, Generation: 1, Task: "default", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: r.key, Generation: 1, Task: "default", Position: 2, Role: "reviewer", Type: "review"},
			{Issue: r.key, Generation: 1, Task: "default", Position: 3, Role: "acceptance", Type: "review", AgentKey: "owner"},
			{Issue: r.key, Generation: 1, Task: "default", Position: 4, Role: "tester", Type: "testing"},
		})
		return seedRunningPlan(context.Background(), tx, r.records, version, []record.PlanTask{task}, steps,
			map[string]record.RunEntry{"default": {Entry: 1}}, map[string]claim.Token{"default": r.token(claim.RoleImplementer)})
	})
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: r.token(claim.RoleArchitect), Project: r.project, Tree: r.key, Issue: r.key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		ServingGeneration: 1,
	}); err != nil {
		t.Fatalf("record the architect's unfinished launch: %v", err)
	}
	writePrompt(t, r.cfg, r.token(claim.RoleArchitect))
	r.bootLogged()
	r.arch = r.claimant(claim.RoleArchitect, "ses_architect")
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.startTurn("")
	if status, failure := r.imp.complete("implemented", head, "", r.imp.handoff("implement")); status != http.StatusOK {
		t.Fatalf("implementer completion = %d %+v", status, failure)
	}
	r.imp.endTurn()
	r.waitFor("the real Git issue in reviewing", func(got api.Issue) bool { return got.Phase == phase.Reviewing })
	r.reviewer = r.claimant(claim.RoleReviewer, "ses_reviewer")
	r.reviewer.takeTask("Phase: reviewing")
	r.github.answers("clean", false)
	r.publishSettlementOf(r.number, head, 1, []string{conflictRequiredCheck}, nil)
	if status, failure := r.reviewer.complete("reviewed", head, "", r.reviewer.handoff("review")); status != http.StatusOK {
		t.Fatalf("reviewer completion = %d %+v", status, failure)
	}
	r.reviewer.endTurn()
	r.publishReviewAs(r.number, "approved", head, legionFooter(r.reviewer.session, head), 1, 1)
	r.waitFor("the real Git issue in accepting", func(got api.Issue) bool { return got.Phase == phase.Accepting })
	r.published(r.key)
	r.heard, r.refused = r.heardOn(r.key), r.refusalsOn(r.key)

	// Main advances after approval, changing the same line as the task.
	git.Run(seed, "git", "switch", "--quiet", conflictBase)
	main := commit(seed, "value=main\n", "main advances")
	git.Run(seed, "git", "push", "--quiet", "origin", conflictBase)
	r.github.mu.Lock()
	r.github.also["/git/ref/heads/"+conflictBase] = map[string]any{
		"ref": "refs/heads/" + conflictBase, "object": map[string]string{"sha": main},
	}
	r.github.mu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"kind": "push", "repo": liveRepo, "ref": "refs/heads/" + conflictBase, "before": base, "after": main,
		"changed_paths": "change.txt", "changed_paths_truncated": "false", "forced": "false",
		"pusher": "another-author", "commit_count": "1", "head_subject": "main advances",
	})
	if err != nil {
		t.Fatal(err)
	}
	r.waitProcessed(r.publish(fmt.Sprintf("%s.push.branch.%s", r.githubSubjectPrefix(), conflictBase), "github",
		fmt.Sprintf("real-base-%d", r.number), string(payload)))
	bound := testwait.Bounded(t, conflictSecondReadBound, time.Second)
	r.awaitLogged(conflictSecondReadLine, r.key, bound)
	if !r.run("step-real-git-confirmed-conflict-after-review", func() {
		const guard = "workflow: a confirmed conflict after the review waits for the merger"
		r.holds("confirmed-conflict-decision-reached", "the daemon's decision on the confirmed conflict", func() bool {
			return len(r.loggedFor(guard, r.key)) != 0 || len(r.loggedFor(conflictAskedLine, r.key)) != 0
		})
		if held, asked := r.loggedFor(guard, r.key), r.loggedFor(conflictAskedLine, r.key); len(held) == 0 || len(asked) != 0 ||
			held[0].Attrs["phase"] != string(phase.Accepting) || held[0].Attrs["why"] != string(record.ConflictRequiresCurrent) {
			r.fail("post-review-conflict-waits-for-merger", "confirmed conflict: guard logs %+v, merge asks %+v; want the accepting guard for the strict rule and no ask", held, asked)
		}
		if pr := r.pullRequestOf(r.key); pr.ConflictingHead != head || pr.MergeForward != nil {
			r.fail("post-review-conflict-waits-for-merger", "confirmed conflict = %+v, want head %s and no merge requested in accepting", pr.MergeForward, head)
		}
	}) {
		return
	}

	r.arch.startTurn("")
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": r.arch.grant(), "issue": r.key}, false)
	if status != http.StatusOK {
		t.Fatalf("the architect's sign-off = %d %s", status, body)
	}
	r.arch.endTurn()
	r.waitFor("the real Git issue in testing after acceptance", func(got api.Issue) bool { return got.Phase == phase.Testing })
	tester := r.claimant(claim.RoleTester, "ses_tester")
	tester.takeTask("Phase: testing")
	if status, failure := tester.complete("tested", head, "pass", tester.handoff("test")); status != http.StatusOK {
		t.Fatalf("tester completion = %d %+v", status, failure)
	}
	tester.endTurn()
	r.waitFor("the real Git issue in retro", func(got api.Issue) bool { return got.Phase == phase.Retro })
	r.imp.takeTask("Phase: retro")
	rating, reason := 4, "The plan fit the work."
	if status, failure := r.imp.completeWith(api.HandoffCompleteRequest{Summary: "retro complete", Commit: head,
		PlanRating: &rating, PlanReason: &reason}); status != http.StatusOK {
		t.Fatalf("retro completion = %d %+v", status, failure)
	}
	r.imp.endTurn()
	r.waitFor("the real Git issue in merging", func(got api.Issue) bool { return got.Phase == phase.Merging })
	r.merger = r.claimant(claim.RoleMerger, "ses_merger")
	r.merger.takeTask("Phase: merging")
	asked := r.awaitLogged(conflictAskedLine, r.key, bound)
	if asked.Attrs["phase"] != string(phase.Merging) || asked.Attrs["head"] != head {
		t.Fatalf("the merge-forward ask = %+v, want the merger asked at %s in merging", asked.Attrs, head)
	}
	told := r.awaitHeard(claim.RoleMerger, 1, bound)
	if !strings.Contains(told[0].Message, "The merge and its conflict are yours to resolve") {
		t.Fatalf("the merger was told %q, want the request to resolve the conflict", told[0].Message)
	}

	// The merger's workspace fetches and merges the actual main. A successful merge command here
	// would invalidate the conflict case; resolve the unmerged file, then push the resulting commit.
	git.Run(dir, "git", "clone", "--quiet", "--branch", branch, origin, merger)
	if out, err := git.Try(merger, "git", "merge", "--no-ff", "--no-commit", "origin/"+conflictBase); err == nil || !strings.Contains(out, "CONFLICT") {
		t.Fatalf("merging real main did not conflict: %v\n%s", err, out)
	}
	if unmerged := strings.TrimSpace(git.Out(merger, "git", "diff", "--name-only", "--diff-filter=U")); unmerged != "change.txt" {
		t.Fatalf("unmerged files = %q, want change.txt", unmerged)
	}
	writeFile(merger, "value=task\n")
	git.Run(merger, "git", "add", "change.txt")
	git.Run(merger, "git", "commit", "--quiet", "-m", "Merge main and resolve conflict")
	mergedHead := strings.TrimSpace(git.Out(merger, "git", "rev-parse", "HEAD"))
	parents := strings.Fields(git.Out(merger, "git", "rev-list", "--parents", "-n", "1", mergedHead))
	if !slices.Equal(parents, []string{mergedHead, head, main}) {
		t.Fatalf("merge parents = %v, want %s then %s", parents, head, main)
	}
	git.Run(merger, "git", "push", "--quiet", "origin", branch)
	r.github.answers("blocked", true)
	r.pushAs(head, mergedHead, "Merge main and resolve conflict", implementerLogin)
	r.holds("real-merge-read", "the judgement of the real merge", func() bool {
		read := moveReadOf(r.pullRequestOf(r.key), head, mergedHead)
		return read != nil && read.Forward != nil && *read.Forward
	})
	if got := r.issue(r.key).Phase; got != phase.Merging {
		r.fail("real-merge-stays-in-merging", "%s is in %s after the real merge", r.key, got)
	}
	// GitHub answers mergeability from the real origin (liveGitHub's mergeable), so only a real merge reads clean.
	var mergedRead loggedRecord
	if !testwait.Holds(bound, 100*time.Millisecond, func() bool {
		lines := r.logged.matching(func(kept loggedRecord) bool {
			return kept.Message == workflow.MergeStateReadLine && kept.Attrs["issue"] == r.key &&
				kept.Attrs["head"] == mergedHead && kept.Attrs["recordedHead"] == mergedHead
		})
		if len(lines) > 0 {
			mergedRead = lines[0]
		}
		return len(lines) > 0
	}) {
		r.fail("real-merge-reads-clean", "the daemon logged no read of GitHub's merge state of %s within %s", mergedHead, bound)
	}
	if pr := r.pullRequestOf(r.key); mergedRead.Attrs["mergeable"] != string(record.MergeabilityMergeable) ||
		pr.ConflictingHead == mergedHead || pr.ConflictRead != nil && pr.ConflictRead.Head == mergedHead {
		r.fail("real-merge-reads-clean", "the daemon read %s as mergeable %v, and its record holds conflicting head %q and first conflict read %+v; want %s read clean",
			mergedHead, mergedRead.Attrs["mergeable"], pr.ConflictingHead, pr.ConflictRead, mergedHead)
	}
	r.published(r.key)
	mergerMessages := r.heardOn(r.key)[claim.RoleMerger]
	if got := strings.TrimSpace(git.Out(dir, "git", "--git-dir", origin, "rev-parse", "refs/heads/"+conflictBase)); got != main {
		t.Fatalf("origin main = %s before CI settled, want %s", got, main)
	}

	// Run the fixture's required check on the actual merge before reporting its settlement.
	git.Run(merger, "git", "diff", "--check", main+"..."+mergedHead)
	if got := git.Out(merger, "git", "show", mergedHead+":change.txt"); got != "value=task\n" {
		t.Fatalf("the merge resolved the task's file to %q", got)
	}
	r.github.answers("clean", false)
	r.publishSettlementOf(r.number, mergedHead, 2, []string{conflictRequiredCheck}, nil)
	settled := fmt.Sprintf("Pull request %s#%d: CI settled at %s.", liveRepo, r.number, mergedHead)
	r.holds("real-merger-told-the-check", "the merger's settlement message for the real merge", func() bool {
		messages := r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleMerger))
		return len(messages) > mergerMessages && slices.ContainsFunc(messages[mergerMessages:], func(m listenerPublish) bool {
			return strings.HasPrefix(m.Message, settled) && strings.Contains(m.Message, fmt.Sprintf("%q succeeded", conflictRequiredCheck))
		})
	})
	git.Run(seed, "git", "fetch", "--quiet", "origin", branch)
	git.Run(seed, "git", "merge", "--quiet", "--no-ff", "--no-edit", "FETCH_HEAD")
	final := strings.TrimSpace(git.Out(seed, "git", "rev-parse", "HEAD"))
	git.Run(seed, "git", "push", "--quiet", "origin", conflictBase)
	if got := strings.TrimSpace(git.Out(dir, "git", "--git-dir", origin, "rev-parse", "refs/heads/"+conflictBase)); got != final {
		t.Fatalf("origin main = %s, want the actual merge %s", got, final)
	}
	payload, err = json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(r.number), "merged": "true",
		"merge_commit_sha": final, "head_sha": mergedHead, "base_ref": conflictBase, "head_ref": branch, "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.waitProcessed(r.publish(fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), r.number), "github",
		fmt.Sprintf("real-merge-%d", r.number), string(payload)))
	r.holds("real-merge-done", "the real merge completing the issue", func() bool { return r.issue(r.key).Phase == phase.Done })
	r.published(r.key)
	settlementPrefix := fmt.Sprintf("Pull request %s#%d: CI settled at ", liveRepo, r.number)
	for _, message := range r.notices.acceptedOn(r.roleTopic(r.key, claim.RoleReviewer))[r.heard[claim.RoleReviewer]:] {
		if !strings.HasPrefix(message.Message, settlementPrefix) {
			r.fail("real-merge-no-review", "the reviewer received %q after approving the original head", message.Message)
		}
	}
	if refused := r.refusalsOn(r.key)[claim.RoleReviewer]; refused != r.refused[claim.RoleReviewer] {
		r.fail("real-merge-no-review", "the reviewer refused %d messages after approval", refused-r.refused[claim.RoleReviewer])
	}
	for _, line := range r.mergeForwardsLogged(r.key) {
		if line.Attrs["step"] == string(record.MergeForwardReview) {
			r.fail("real-merge-no-review", "the daemon asked for a review of the real merge: %+v", line.Attrs)
		}
	}
	r.note("read back: the merger resolved and pushed %s with parents %s and %s; origin main holds %s", mergedHead, head, main, final)
}
