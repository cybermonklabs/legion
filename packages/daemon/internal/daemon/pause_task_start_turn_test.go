package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// taskStartTurnBound is the wall time a paced start may take from its turn to its launch. A paced positional
// relaunch launches within a second of its turn; a task start whose turn only left its read to the reconcile
// loop's retry (repositories.go, 30 seconds at first) launched about 30 seconds after it.
const taskStartTurnBound = 15 * time.Second

// A task process start the wake pacing held launches at its turn, as a paced positional relaunch does: the
// turn reads the task's issue at once, and that read's pass starts the process.
func TestAPacedTaskStartLaunchesAtItsTurn(t *testing.T) {
	t.Parallel()
	const tasks = 4
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.ControllerLaunch = config.ControllerLaunchOperator
		cfg.AdmissionCap = tasks + 2
	})
	work := r.taskWork()
	var workers []claim.Token
	for n := 1; n <= tasks; n++ {
		r.seedIdleTaskWorker(work, r.issue(n), claim.RoleImplementer)
		workers = append(workers, r.token(r.issue(n), claim.RoleImplementer))
	}
	control := r.token(r.issue(tasks+1), claim.RoleImplementer)
	r.seed(r.root(r.issue(tasks+1), phase.Implementing), r.unfinished(r.issue(tasks+1), claim.RoleImplementer))
	r.boot()
	for n, token := range workers {
		r.awaitTaskLaunchHeld(work, r.issue(n+1), token)
	}
	r.parkRelaunch(control)
	pause := r.pauseProject()
	all := append(slices.Clone(workers), control)
	// The resume comes once each claim's stop has ended with the launch the pause owes it: a stop whose end lands
	// after the resume owes nothing (supervise/pause.go withPauseOwed), and that start is not this test's.
	testwait.Eventually(t, "the pause to stop each claim with the launch it owes it", func() bool {
		for _, token := range all {
			if r.claim(token).State != supervise.StateQueued || !r.owesLaunch(pause.ID, token) {
				return false
			}
		}
		return true
	})

	before, mark := len(r.rt.launches()), r.mark()
	r.resumeProject()
	launched := func(token claim.Token) int {
		count := 0
		for _, launch := range r.rt.launches()[before:] {
			if launch.claim == token {
				count++
			}
		}
		return count
	}
	testwait.Eventually(t, "each start after the resume to launch or wait for its turn", func() bool {
		waiting := r.state().WakesWaiting
		for _, token := range all {
			if launched(token) == 0 && !slices.ContainsFunc(waiting, func(w api.WakeWaiting) bool { return w.Claim == token }) {
				return false
			}
		}
		return true
	})
	held := map[claim.Token]bool{}
	for range all {
		waiting := r.state().WakesWaiting
		if len(waiting) == 0 {
			break
		}
		slices.SortStableFunc(waiting, func(a, b api.WakeWaiting) int { return a.DueAt.Compare(b.DueAt) })
		next := waiting[0]
		held[next.Claim] = true
		r.clock.advanceTo(next.DueAt)
		turn := time.Now()
		if !testwait.Holds(taskStartTurnBound, 100*time.Millisecond, func() bool { return launched(next.Claim) > 0 }) {
			t.Fatalf("%s did not launch within %s of wall time after its turn at %s; its wake lines: %v",
				next.Claim, taskStartTurnBound, next.DueAt, r.linesOf(supervise.WakeRanMessage, next.Claim))
		}
		t.Logf("%s launched %s of wall time after its turn", next.Claim, time.Since(turn).Round(100*time.Millisecond))
	}

	wakes := r.linesAfter(mark, supervise.WakeRanMessage)
	for _, token := range workers {
		if !held[token] {
			t.Fatalf("the pacing did not hold %s's task process start after the resume: want each task start held to its turn", token)
		}
		if got := launched(token); got != 1 {
			t.Fatalf("%s launched %d times after the resume, want once", token, got)
		}
		var of []map[string]any
		for _, line := range wakes {
			if line["claim"] == string(token) {
				of = append(of, line)
			}
		}
		if len(of) != 1 || of[0]["paced"] != true || of[0]["waited"] != true || of[0]["kind"] != string(supervise.WakeLaunch) {
			t.Fatalf("%s's wake lines after the resume are %v, want one paced launch that waited for its turn", token, of)
		}
	}
}
