package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The catch-up a start writes for an architect whose process is up and in no turn goes to it at
// once under a rate, and so does the notice written to that architect after it. The rig paces at
// eight a minute in bursts of one, and its test clock stands still, so a catch-up that took a turn
// of the pacing would leave the first of the two starts' catch-ups out and hold the second, and
// the notice behind it, until the clock moved an interval.
func TestACatchUpAndTheNoticeAfterItReachAnIdleArchitectAtOnceUnderARate(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	if r.cfg.WorkerWakesPerMinute == 0 {
		t.Fatal("the rig sets no wake rate: this test proves nothing")
	}
	issues := []string{r.issue(1), r.issue(2)}
	architects := make([]claim.Token, len(issues))
	for i, issue := range issues {
		architect := r.running(issue, claim.RoleArchitect, supervise.StateIdle)
		r.seed(r.root(issue, phase.Implementing), architect)
		r.envoy.hold(architect.Token)
		architects[i] = architect.Token
	}
	r.boot()

	published := make([]int, len(issues))
	for i, issue := range issues {
		published[i] = len(r.envoy.publishedTo(architects[i]))
		r.enqueue(issue, record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleArchitect, Generation: 1})
	}
	r.eventually("both starts to run", func() bool {
		for _, issue := range issues {
			for _, row := range r.outboxRows(issue) {
				if row == "supervise/start" {
					return false
				}
			}
		}
		return true
	})
	for _, issue := range issues {
		r.enqueue(issue, record.Notice{Kind: "phase-finished", Role: claim.RoleArchitect, Phase: phase.Planning,
			Summary: "the planner of " + issue + " finished"})
	}

	at := r.clock.Now()
	delivered := testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		for i, issue := range issues {
			for _, row := range r.outboxRows(issue) {
				if row == "notice/catch-up" || row == "notice/phase-finished" {
					return false
				}
			}
			if len(r.envoy.publishedTo(architects[i])) < published[i]+2 {
				return false
			}
		}
		return true
	})
	if !delivered {
		for i, issue := range issues {
			t.Logf("%s: outbox rows %v, %d publishes to its architect since the starts", issue, r.outboxRows(issue),
				len(r.envoy.publishedTo(architects[i]))-published[i])
		}
		t.Fatal("a catch-up or the notice after it still waits with the test clock unmoved, want both delivered to each architect at once")
	}
	if now := r.clock.Now(); !now.Equal(at) {
		t.Fatalf("the test clock moved from %s to %s: the deliveries could have been let out by the pacing", at, now)
	}
}
