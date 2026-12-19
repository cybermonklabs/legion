//go:build e2e

// The live proof of a reviewer's first message waiting for its recorded pull request (the
// Verification check c-reviewer-waits), run by scripts/e2e/first-message-reviewer-wait.sh. The rig is
// first_message_live_test.go's: real daemon, this checkout's listener, scratch Dispatch and Oh My
// Pi panes. The reviewer's issue has no recorded pull request when the message is sent: the daemon
// creates the claim at once, names the wait on it and starts no process.
//
//   - event: the launch is retried at a bounded interval, each retry logged, and the test reads
//     those lines (condition 3: the start runs on a bounded retry, not on the pull request's fact).
//   - in-keep: the pull request is recorded within the message's keep; the reviewer starts, and
//     its first input is the message, which it receives once.
//   - leaves-workflow: a second issue leaves the workflow before a pull request is recorded; its
//     reviewer's claim leaves launching and no process starts.
//
// The keep ending, plain or stale, before the pull request is recorded is the listener's to
// answer with a dead letter. This rig cannot set the listener's clock or shorten a session copy's
// one-hour keep, so the stand-in is the listener suite, which runs the real kept-copy code with a
// controlled clock: TestAKeptRoleCopyIsForwardedOrReturned in packages/envoy/cmd/listener, its
// subtests on a copy past its hour with no holder and on a stale copy no walk claimed.
package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReviewerFirstMessageWaitsForItsPullRequest(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	r := startFirstMessageRig(t, "scripts/e2e/first-message-reviewer-wait.sh", "Reviewer wait proof", nil)
	issue := firstMessageIssue(t, r, "Reviewer wait proof", true)
	// A second issue, whose reviewer waits for a pull request until the issue leaves the
	// workflow (subtest leaves-workflow). Both are seeded before the boot, so the stand-in
	// Dispatch the daemon reads holds both (rig_live_test.go, rigOptions.dispatch).
	issue2 := firstMessageIssue(t, r, "Reviewer wait leaves-workflow", true)
	implementer := r.token(issue, claim.RoleImplementer)
	reviewer := r.token(issue, claim.RoleReviewer)
	implementer2 := r.token(issue2, claim.RoleImplementer)
	reviewer2 := r.token(issue2, claim.RoleReviewer)
	r.seed(rigSeed{issue: issue, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."},
		rigSeed{issue: issue2, phase: phase.Implementing, role: claim.RoleImplementer, task: "Implement the issue."})
	seedFirstMessagePlan(t, r, issue, implementer)
	seedFirstMessagePlan(t, r, issue2, implementer2)
	serveFirstMessageGitHub(t, r, issue, firstMessageLiveRepository)

	// No pull request is recorded yet.
	assertNoFirstMessageClaim(t, r, reviewer)
	assertNoFirstMessageClaim(t, r, reviewer2)
	// quiet is what the leaves-workflow step reads to know that the daemon has done everything the
	// retirement started (liveQuiet.settle).
	var quiet liveQuiet
	r.bootWith(quiet.watch)
	r.awaitReady(implementer)
	r.awaitReady(implementer2)
	assertNoFirstMessageClaim(t, r, reviewer)
	assertNoFirstMessageClaim(t, r, reviewer2)

	// The reviewer's first message, sent while no pull request is recorded.
	text := "REVIEWER-FIRST-MESSAGE-" + issue
	r.step("event", func() {
		r.front.blockRole(reviewer)
		for range 2 {
			if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer), text, nil, "reviewer-first-"+issue, rigLaunchSession); err != nil {
				t.Fatal(err)
			}
		}
		r.await("the reviewer's claim created and waiting", 3*time.Minute, func() bool {
			view, found := r.heldClaim(reviewer)
			return found && view.State == string(supervise.StateLaunching) &&
				strings.Contains(view.LastStartFailure, "no pull request is recorded")
		})
		// The launch is tried again at most 30 seconds apart, each try logged: the first try and at
		// least one timer's retry.
		waits := func() []loggedRecord {
			return r.daemon.matching(func(rec loggedRecord) bool {
				return strings.HasPrefix(rec.Message, "supervise: the launch waits for what its spec reads") &&
					rec.Attrs["claim"] == string(reviewer)
			})
		}
		r.await("two logged tries of the reviewer's waiting launch", 2*time.Minute, func() bool { return len(waits()) >= 2 })
		for _, rec := range waits() {
			if rec.Attrs["retryAfter"] != "30s" {
				t.Fatalf("a try of %s's waiting launch logged retryAfter %v, want 30s: %+v", reviewer, rec.Attrs["retryAfter"], rec.Attrs)
			}
		}
		if pane := r.rt.current(reviewer); pane != nil {
			t.Fatalf("the reviewer has a process before its pull request: pid %d", pane.pid)
		}
	})

	r.step("in-keep", func() {
		// Record the pull request within the message's keep: the next try starts the reviewer.
		recordFirstMessagePullRequest(t, r, issue, firstMessageLiveRepository)
		r.front.unblockRole(reviewer)
		firstMessageAwaitInput(t, r, reviewer, text)
		waitFirstMessageStartSettled(t, r, issue, reviewer)
		if n := firstMessageInputCount(t, r, reviewer, text); n != 1 {
			t.Fatalf("the reviewer's transcript holds the message %d times, want once", n)
		}
		assertOneFirstMessageProcess(t, r, reviewer)
	})

	r.step("leaves-workflow", func() {
		// The second issue's reviewer is sent its first message while no pull request exists,
		// then the issue leaves the workflow before one is recorded.
		text2 := "REVIEWER-LEAVES-" + issue2
		if err := rigPublishKept(testwait.Context(t), r.front.url, r.listenerToken, "notifications.role."+string(reviewer2), text2, nil, "reviewer-leaves-"+issue2, rigLaunchSession); err != nil {
			t.Fatal(err)
		}
		r.await("the second reviewer's claim waiting", 3*time.Minute, func() bool {
			view, found := r.heldClaim(reviewer2)
			return found && view.State == string(supervise.StateLaunching) &&
				strings.Contains(view.LastStartFailure, "no pull request is recorded")
		})
		// A person moves the issue to backlog: the stand-in Dispatch the daemon reads moves, and
		// Dispatch's own issue.updated event reaches the daemon's intake, as the other live
		// proofs drive a status change (admission_issues_live_test.go, publishStatus).
		r.board.place(issue2, "backlog", "", true)
		r.publishDispatch("notifications.dispatch.issue."+issue2+".issue.updated", map[string]any{
			"issue_key": issue2, "project": r.cfg.Project, "seq": 2, "type": "issue.updated",
			"actor": map[string]string{"kind": "user", "id": "operator"}, "notify": true,
			"created_at": time.Now().UTC().Format(time.RFC3339Nano),
			"payload": map[string]any{
				"key": issue2, "status": "backlog", "title": "the rig's issue " + issue2, "parent": nil, "rank": "U",
				"labels": liveDispatchLabels(true), "last_seq": 2, "project": r.cfg.Project, "resolved_repo": liveRepo,
			},
		})
		// The second issue is its tree's root, and this rig's linger is zero, so the tree's cleanup
		// retires its claims at once, the waiting reviewer's among them: it is released, retired
		// with no process. (A child that leaves, or a root that lingers, has its waiting reviewer
		// suspended at the next try instead: TestReviewerWaitingForPullRequestStopsWhenIssueLeaves.)
		// A launch refused for want of a recorded pull request would end failed, which this refuses.
		// Read by its token: the claim list shows no retired claim of an ended tree, and a zero
		// linger ends this one at once.
		r.await("the second reviewer's claim retired", 2*time.Minute, func() bool {
			return r.d.claim(reviewer2).State == string(supervise.StateRetired)
		})
		// The retirement ends every try of the waiting launch (supervise's letGo), so once the
		// daemon has settled no try may still be armed: a try left armed would act on the retired
		// claim when it fires, reviewPullRequestRetry after the last.
		quiet.settle(t, r.st, []string{issue2}, []claim.Token{reviewer2}, nil)
		if machine, ok := quiet.sup.Load().Machine(reviewer2); ok && machine.Armed(supervise.TimerRelaunch) {
			t.Fatalf("the second reviewer's retired claim still holds an armed try of its waiting launch, want none: the retirement ends every try")
		}
		if view := r.d.claim(reviewer2); view.State != string(supervise.StateRetired) {
			t.Fatalf("the second reviewer's claim once the daemon settled = %+v, want it still retired", view)
		}
		if pane := r.rt.current(reviewer2); pane != nil {
			t.Fatalf("the backlogged issue's reviewer has a process: pid %d", pane.pid)
		}
		if n := firstMessageLaunchCount(r, reviewer2); n != 0 {
			t.Fatalf("the backlogged issue's reviewer was launched %d times, want none", n)
		}
	})
}
