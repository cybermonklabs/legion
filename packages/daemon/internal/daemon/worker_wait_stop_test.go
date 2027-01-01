package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A measurement: a person stops a worker that waits, and the wait ends.
func TestMeasureTheEndOfAWorkersWaitUnderAPersonsStop(t *testing.T) {
	t.Parallel()
	for name, blocked := range map[string]bool{"its time comes": false, "its blockers are done": true} {
		for _, stops := range []bool{false, true} {
			t.Run(name+map[bool]string{false: ", no stop", true: ", under a stop"}[stops], func(t *testing.T) {
				t.Parallel()
				r := newPauseDaemonRig(t, nil)
				issue := r.issue(1)
				implementer := r.running(issue, claim.RoleImplementer, supervise.StateIdle)
				r.seed(r.root(issue, phase.Implementing), implementer, r.running(issue, claim.RoleArchitect, supervise.StateIdle))
				blocker := r.issue(9)
				if blocked {
					r.startsBlockedBy(issue, blocker)
				}
				r.boot()
				r.dialShim(pauseRigBootToken(implementer.Token))
				run := openRunOf(t, r.pool, r.records, issue, implementer.Token)
				if stops {
					r.handle(implementer.Token, supervise.RequestStop{Claim: implementer.Token, By: supervise.AskedByOperator, Asked: true})
					r.eventually("the stop of the implementer", func() bool {
						held := r.claim(implementer.Token)
						return held.State == supervise.StateQueued && held.StopHolds()
					})
				}
				declared := r.clock.Now().UTC().Add(-time.Minute)
				wake := declared.Add(time.Minute)
				if blocked {
					wake = declared.Add(time.Hour)
				}
				r.applyFact("api", "wait-declared:live-wait", intake.WaitDeclared{Run: run.Ref, Claim: implementer.Token, Generation: implementer.Generation,
					Session: implementer.Session, ID: "live-wait", WaitingOn: "the merge window", At: declared, WakeAt: wake, TakenEntry: run.Entry.Entry})
				if blocked {
					r.board.place(blocker, "done", "", false)
					r.board.sequence(blocker, "V", 100)
					r.applyFact("dispatch", "blocker-done:"+blocker,
						intake.DispatchIssue{Key: blocker, Seq: 100, Type: "issue.closed", Status: "done", Title: blocker, Rank: "V"})
				}
				ended := func() bool {
					wait := openRunOf(t, r.pool, r.records, issue, implementer.Token).Wait
					return wait == nil || wait.EndedAt != nil
				}
				r.eventually("the end of the wait", ended)
				time.Sleep(8 * time.Second)
				held, launches := r.claim(implementer.Token), len(r.rt.launchesOf(implementer.Token))
				t.Logf("OBSERVED: %s, stop %t: the implementer is %s, a stop holds: %t, it was launched %d times, and holds %+v",
					name, stops, held.State, held.StopHolds(), launches, held.Pending)
				if stops && (launches != 0 || !held.StopHolds()) {
					t.Error("the end of its wait started the worker that a person stopped")
				}
			})
		}
	}
}
