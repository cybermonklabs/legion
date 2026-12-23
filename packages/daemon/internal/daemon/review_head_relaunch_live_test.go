//go:build e2e

// stream as its pane's shim drives it, taking each task the daemon publishes to its role from
// Envoy's listener stand-in as its agent takes the card (handoffClaimant). GitHub's REST API is
// reviewRangeGitHub, which answers each pull request at the head the step last set, on a base tip
// of its own.
// generation is the pane the driver brings up with that launch's boot token: its shim dials the
// worker stream with it, and its session takes the claim's role from the listener stand-in once it
// registers, which closes the queue of the pane before it, so a task that reaches a pane reached
// that launch's process and no other. shared_review_live_test.go and
package daemon

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type reviewHeadRelaunchLive struct {
	*reviewRangeLive
	moved, held *reviewRangeIssue
}

//nolint:paralleltest // it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live).
func TestReviewHeadRelaunchLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newReviewHeadRelaunchLive(t)
	r.step("round-1-launches-the-reviewer-at-the-first-head", r.roundOneAtTheFirstHead)
	r.step("round-2-relaunches-the-reviewer-at-the-moved-head", r.roundTwoAtTheMovedHead)
	r.step("a-send-at-the-same-head-relaunches-nothing", r.sendAtTheSameHead)
	r.step("control-a-held-head-relaunches-nothing", r.controlAtAHeldHead)
}

func newReviewHeadRelaunchLive(t *testing.T) *reviewHeadRelaunchLive {
	t.Helper()
	rig, issues := startReviewRange(t, "scripts/e2e/review-head-relaunch.sh", "RH", "Review head relaunch live proof",
		reviewRangeTitled{"moved", "the reviewer starts again where its pull request moved"},
		reviewRangeTitled{"held", "a control whose branch keeps one commit"})
	return &reviewHeadRelaunchLive{reviewRangeLive: rig, moved: issues[0], held: issues[1]}
}

func (r *reviewHeadRelaunchLive) roundOneAtTheFirstHead() {
	issue := r.moved
	task := r.roundOne(issue)
	r.launchedAt(issue, issue.first)
	r.namesHead("the reviewer's task of round 1", task, issue.first)
}

func (r *reviewHeadRelaunchLive) roundTwoAtTheMovedHead() {
	issue := r.moved
	r.requestChanges(issue)
	first := issue.reviewer
	task := r.roundTwo(issue, issue.second)
	second := issue.reviewer
	if second.generation <= first.generation {
		r.t.Fatalf("the reviewer of round 2 is generation %d, want one above %d, the generation launched at %s", second.generation, first.generation, issue.first)
	}
	spec := r.launchedAt(issue, issue.second)
	if file := handoffSessionFile(first.session); spec.ResumeSessionFile != file {
		r.t.Fatalf("the reviewer's generation %d resumes session file %q, want %s, the session its generation %d registered", second.generation, spec.ResumeSessionFile, file, first.generation)
	}
	r.note("generation %d resumes %s, the session generation %d registered", second.generation, spec.ResumeSessionFile, first.generation)
	r.namesHead("the reviewer's task of round 2", task, issue.second)
	r.sentNothingMore(first)
	r.note("the task of round 2 reached the pane of generation %d alone, whose shim dialled with the boot token of the launch at %s; the pane of generation %d, launched at %s, took no task after its task of round 1",
		second.generation, issue.second, first.generation, issue.first)
}

func (r *reviewHeadRelaunchLive) sendAtTheSameHead() {
	issue := r.moved
	reviewer := issue.reviewer
	reviewer.endTurn()
	bound := testwait.Bounded(r.t, 2*time.Minute, time.Second)
	testwait.WithinPolling(r.t, bound, testwait.Poll, "the reviewer of "+issue.key+" idle after its turn of round 2", func() bool {
		return r.d.claim(reviewer.token).State == string(supervise.StateIdle)
	})
	const task = "Read the pull request at its recorded head once more, then end your turn."
	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(reviewer.token)+"/deliver", api.DeliverRequest{Task: task}, true); status != http.StatusOK {
		r.t.Fatalf("deliver %q to %s = %d %s, want 200", task, reviewer.token, status, body)
	}
	r.note("delivered the operator's task to %s at generation %d, the record still at %s", reviewer.token, reviewer.generation, issue.second)
	sent := reviewer.awaitTask(task).Message
	r.note("the pane of generation %d took the operator's task: %q", reviewer.generation, sent)
	r.namesHead("the operator's task", sent, issue.second)
	r.noRelaunch(issue)
	r.launchedAt(issue, issue.second)
	reviewer.endTurn()
}

func (r *reviewHeadRelaunchLive) controlAtAHeldHead() {
	issue := r.held
	task := r.roundOne(issue)
	r.launchedAt(issue, issue.first)
	r.namesHead("the held issue's reviewer task of round 1", task, issue.first)
	r.requestChanges(issue)
	task = r.roundTwo(issue, issue.first)
	r.namesHead("the held issue's reviewer task of round 2", task, issue.first)
	r.noRelaunch(issue)
	r.launchedAt(issue, issue.first)
	issue.reviewer.endTurn()
}

func (r *reviewHeadRelaunchLive) launchedAt(issue *reviewRangeIssue, head string) runtime.SpawnSpec {
	t := r.t
	t.Helper()
	token, generation := issue.reviewer.token, issue.reviewer.generation
	var spec runtime.SpawnSpec
	for _, call := range launchesSince(r.rt, token, 0) {
		if call.Spec.Generation == generation {
			spec = call.Spec
		}
	}
	if spec.Claim != token {
		t.Fatalf("the runtime recorded no launch of %s at generation %d", token, generation)
	}
	base := r.pulls.base(issue.key)
	if spec.ReviewHead != head || spec.ReviewBase != base {
		t.Fatalf("the launch of %s at generation %d reviews %s..%s, want %s..%s", token, generation, spec.ReviewBase, spec.ReviewHead, base, head)
	}
	held, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil || !found {
		t.Fatalf("read the claim %s from the daemon's store: found %t, %v", token, found, err)
	}
	if held.ReviewLaunchHead != head || held.ReviewLaunchGeneration != generation {
		t.Fatalf("the claims record of %s holds review_launch_head %q at review_launch_generation %d, want %s at %d",
			token, held.ReviewLaunchHead, held.ReviewLaunchGeneration, head, generation)
	}
	if got := r.d.claim(token).Generation; got != generation {
		t.Fatalf("the daemon's state names %s at generation %d, want %d", token, got, generation)
	}
	r.note("%s generation %d: launched reviewing %s..%s (the spec's ReviewHead, a process's LEGION_REVIEW_HEAD); claims.review_launch_head %s at review_launch_generation %d; the daemon's state at generation %d",
		token, generation, spec.ReviewBase, spec.ReviewHead, held.ReviewLaunchHead, held.ReviewLaunchGeneration, generation)
	return spec
}

func (r *reviewHeadRelaunchLive) namesHead(what, task, head string) {
	r.t.Helper()
	label := reviewround.LaunchHeadLabel + ": "
	body, closing, named := reviewround.Split(task)
	want := "\n\n" + label + head + "."
	if !named || !strings.HasSuffix(body, want) || strings.Count(task, label) != 1 {
		r.t.Fatalf("%s = %q, want it to name %q once, just before its two closing sentences", what, task, strings.TrimSpace(want))
	}
	r.note("%s names %q just before %q", what, strings.TrimSpace(want), closing)
}

// sentNothingMore holds that the daemon published c's pane no task after the task its step took
// last. A relaunch let c's pane go (relaunchClaimant, letGo) and registered the new pane on c's
// session, whose take of the claim's role closed the queue c's listener read (listen), so a task
// the daemon published while c's pane held the role is in that queue. So the check waits for c's
// listener to return at that queue's end, and c's reader at its connection's end (shim.serving),
// failing on any task the listener hands on meanwhile, and then reads once more for a task handed
// on as it returned. The wait runs on a goroutine of its own that closes ended: a listener handing
// a task to a full channel returns only once the task is taken, which this loop does.
func (r *reviewHeadRelaunchLive) sentNothingMore(c *handoffClaimant) {
	r.t.Helper()
	ended := make(chan struct{})
	go func() {
		c.sh.serving.Wait()
		close(ended)
	}()
	bound := testwait.Bounded(r.t, time.Minute, time.Second)
	deadline := time.After(bound)
	for {
		select {
		case task := <-c.tasks:
			r.t.Fatalf("the pane of %s's generation %d took task %q after its last task", c.token, c.generation, task.Message)
		case <-ended:
			select {
			case task := <-c.tasks:
				r.t.Fatalf("the pane of %s's generation %d took task %q after its last task", c.token, c.generation, task.Message)
			default:
			}
			return
		case <-deadline:
			r.t.Fatalf("the listener and the reader of %s's generation %d did not reach the end of their queue and connection within %s, so what it was sent is unread",
				c.token, c.generation, bound)
		}
	}
}

func (r *reviewHeadRelaunchLive) noRelaunch(issue *reviewRangeIssue) {
	t := r.t
	t.Helper()
	token, generation := issue.reviewer.token, issue.reviewer.generation
	var relaunch runtime.SpawnSpec
	if testwait.Holds(liveSettle, 100*time.Millisecond, func() bool {
		for _, call := range launchesSince(r.rt, token, 0) {
			if call.Spec.Generation > generation {
				relaunch = call.Spec
				return true
			}
		}
		return false
	}) {
		t.Fatalf("%s was launched again at generation %d, reviewing %s, after generation %d, want no launch at an unchanged head",
			token, relaunch.Generation, relaunch.ReviewHead, generation)
	}
	if got := r.d.claim(token).Generation; got != generation {
		t.Fatalf("the daemon's state names %s at generation %d, want %d", token, got, generation)
	}
	r.note("for %s no launch of %s above generation %d, which the daemon's state still names", liveSettle, token, generation)
}
