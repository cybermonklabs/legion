package daemon

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskRetryHold = 3 * time.Second

const taskRetryStart = 90 * time.Second

const taskRetryLegacyRestart = "api: a retry restarted a phase"

// TestAnOperatorRetryOfAStoppedTaskWorkerStartsItsNextLaunch stops a worker that holds the delivery of
// the task launch it took, the way `legion claims stop` does, and then retries it, the way `legion claims
// retry` does, through the operator routes of a running daemon. The stop keeps that delivery, and the
// supervisor refuses every other delivery while it is held, so a phase start row reaches the worker no
// more: the retry must give the task back to its reconcile, which retires the launch the worker held and
// starts the next one. Four things are checked: that the stop holds against the reads queued before the
// retry, that a replayed retry adds no second launch, that no stale work takes the next launch's process
// away, and, in a run of this test on a daemon without the fix, that the retry answers 202 and starts
// nothing.
func TestAnOperatorRetryOfAStoppedTaskWorkerStartsItsNextLaunch(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.AdmissionCap = 8
		cfg.WorkerWakesPerMinute, cfg.WorkerWakeBurst = 1200, 1
	})
	issue := r.issue(1)
	token := r.token(issue, claim.RoleImplementer)
	root := r.root(issue, phase.Implementing)
	root.LastDispatchSeq = pauseTaskWorkRevision
	r.seed(root, inIssueWorkspace(r.running(issue, claim.RoleImplementer, supervise.StateIdle)))
	work := r.taskWork()
	work.give(issue, claim.RoleImplementer)
	r.boot()

	var took claim.TaskLaunch
	var binding string
	r.eventually("the boot to bind the implementer of "+issue+" to the launch of its task", func() bool {
		c := r.claim(token)
		if c.Pending == nil || c.Pending.TaskLaunch == nil || !work.bound(issue, c.Session) {
			return false
		}
		took, binding = *c.Pending.TaskLaunch, c.Pending.ID
		return true
	})
	latest := func() store.SavedTaskLaunch {
		t.Helper()
		l, found, err := r.st.LatestTaskLaunch(r.ctx, took.Issue, took.Task, took.Attempt)
		if err != nil {
			t.Fatalf("read the latest launch of the %s task of %s: %v", took.Task, took.Issue, err)
		}
		if !found {
			return store.SavedTaskLaunch{}
		}
		return l
	}
	launches := func() int { return len(r.rt.launchesOf(token)) }
	phaseStarts := func() int {
		return r.count(`select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'start'`,
			issue, string(record.OutboxKindSupervise))
	}
	say := func(what string) string {
		c := r.claim(token)
		l := latest()
		return fmt.Sprintf("%s: %s stands %s, generation %d, process %+v, stop mark %d at last start row %d, delivery %+v; "+
			"the latest launch of its task is %d (binding %s, ended %v, process generation %d); it made %d runtime launches in all; "+
			"%d phase start rows wait in the outbox", what, token, c.State, c.Generation, c.Locator, c.StoppedStartRow, c.LastStartRow,
			c.Pending, l.Launch, l.BindingID, l.EndedAt, l.ProcessGeneration, launches(), phaseStarts())
	}
	spawned := launches()

	if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil, true); status/100 != 2 {
		t.Fatalf("the operator's stop of %s = %d; body %s", token, status, body)
	}
	stopped := r.awaitState(token, supervise.StateQueued, "the operator's stop ends its session and keeps its task")
	if stopped.Locator != nil || !stopped.StopHolds() || stopped.Pending == nil || stopped.Pending.TaskLaunch == nil ||
		*stopped.Pending.TaskLaunch != took || stopped.Pending.ID != binding {
		t.Fatalf("the premise does not stand. %s; want it queued with no process, the stop mark holding and the delivery %s of launch %d kept",
			say("after the operator's stop"), binding, took.Launch)
	}

	r.applyFact("listener", "a-wake-queued-after-the-stop", intake.ListenerWake{Kind: intake.ListenerWakeRole,
		Role: string(token), At: r.clock.Now(), Report: "a message for the stopped worker"})
	ranAPassAfterTheStop := testwait.Holds(taskRetryHold, testwait.Poll, func() bool { return latest().EndedAt != nil })
	if again := launches() - spawned; again != 0 || latest().Launch != took.Launch || r.claim(token).State != supervise.StateQueued {
		t.Fatalf("the reads queued after the stop brought the worker back. %s; want no runtime launch, no launch past %d and the worker left queued: "+
			"an explicit stop holds until a newly authorized retry", say("after a wake and the task roster's own pass"), took.Launch)
	}
	if !ranAPassAfterTheStop {
		t.Fatalf("no pass of the task roster reached the launch %s holds within %s: the end of launch %d is still unwritten, so this run cannot say "+
			"whether a queued read is refused while the stop holds. %s", token, taskRetryHold, took.Launch, say("after the stop"))
	}

	mark := r.mark()
	rows := phaseStarts()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil, true)
	if status != http.StatusAccepted {
		t.Fatalf("the operator's retry of %s = %d; body %s, want 202", token, status, body)
	}
	replayed, replayedBody := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil, true)
	started := testwait.Holds(taskRetryStart, testwait.Poll, func() bool {
		l := latest()
		return l.Launch > took.Launch && l.ProcessLocator != nil && launches() > spawned
	})
	if !started {
		t.Fatalf("the operator's retry of %s answered %d and started nothing in %s; the retry sent again answered %d (%s); "+
			"the daemon restarted its phase the legacy way %d times. %s; want the retry to retire launch %d and start launch %d through its task",
			token, status, taskRetryStart, replayed, replayedBody, len(r.linesAfter(mark, taskRetryLegacyRestart)),
			say("after the retry"), took.Launch, took.Launch+1)
	}

	next := latest()
	if made := launches() - spawned; made != 1 || next.Launch != took.Launch+1 || next.Claim != token || next.BindingID == binding {
		t.Fatalf("the retry of %s did not start exactly one next launch of its task. %s; want one runtime launch, launch %d of the same attempt "+
			"and a binding of its own, from the retry and its replay (%d, %d)", token, say("after the retry"), took.Launch+1, status, replayed)
	}
	if legacy := len(r.linesAfter(mark, taskRetryLegacyRestart)); legacy != 0 || phaseStarts() != rows {
		t.Fatalf("the retry of %s restarted its phase the legacy way %d times and left %d phase start rows in the outbox (%d before the retry). %s; "+
			"want neither: a worker that holds a task launch is started again by its task, and a phase start row would be refused while it holds the delivery",
			token, legacy, phaseStarts(), rows, say("after the retry"))
	}

	successor := r.claim(token)
	if successor.Pending == nil || successor.Pending.TaskLaunch == nil || *successor.Pending.TaskLaunch != next.TaskLaunch {
		t.Fatalf("the worker does not hold the delivery of its next launch. %s; want the delivery of launch %d",
			say("after the retry"), next.Launch)
	}
	again, againBody := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", nil, true)
	if lost := testwait.Holds(taskRetryHold, testwait.Poll, func() bool {
		c := r.claim(token)
		return launches()-spawned > 1 || latest().Launch > next.Launch || c.Generation != successor.Generation ||
			c.Locator == nil || c.State == supervise.StateQueued
	}); lost {
		t.Fatalf("the work left over from launch %d took the next launch away. %s; the retry was replayed before the launch (%d) and after it (%d, %s); "+
			"want launch %d left with its process, its generation %d and one runtime launch: no replay starts a second launch, and no stale request "+
			"stops the launch that followed it", took.Launch, say("after the replayed retry"), replayed, again, againBody, next.Launch, successor.Generation)
	}
}
