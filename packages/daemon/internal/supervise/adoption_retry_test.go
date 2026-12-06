package supervise

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// reportGrace is the grace the daemon gives a turn's activity report before the hold that report
// puts on a phase task's adoption lapses (internal/daemon's turnEndReportGrace).
const reportGrace = 13 * time.Second

// turnReportHold is a tester whose phase task is held before its adoption because the
// implementer's turn has just ended and its report is owed. Its IssueBackgroundWork answers as
// the daemon's does (claimBackgroundWork): the hold awaits the report until the grace runs out on
// the harness's clock (retryAt) or the report comes (reported), and is a report of work running,
// which has no deadline, once running is set.
type turnReportHold struct {
	*harness
	bot               runtime.GitIdentity
	retryAt           time.Time
	reported, running bool
}

// newTurnReportHold delivers the tester's phase task while the implementer's report is owed, and
// fails the test unless the task is held.
func newTurnReportHold(t *testing.T) *turnReportHold {
	t.Helper()
	r := &turnReportHold{harness: newHarnessOf(t, testerClaim()),
		bot: runtime.GitIdentity{Name: "legion-tester[bot]", Email: "7+legion-tester[bot]@users.noreply.github.com"}}
	r.deps.Identity = func(context.Context, claim.Role, string) (runtime.GitIdentity, error) { return r.bot, nil }
	turnEnd := r.clock.Now()
	r.retryAt = turnEnd.Add(reportGrace)
	r.deps.IssueBackgroundWork = func(context.Context, string) (AdoptionBackgroundHold, error) {
		switch {
		case r.running:
			return AdoptionBackgroundHold{Holder: testToken, HolderGeneration: 1, Kinds: []string{"async-job"}, Since: turnEnd}, nil
		case r.reported || !r.clock.Now().Before(r.retryAt):
			return AdoptionBackgroundHold{}, nil
		}
		return AdoptionBackgroundHold{Holder: testToken, HolderGeneration: 1, Since: turnEnd, AwaitingReport: true,
			RetryAt: r.retryAt}, nil
	}
	r.restart()
	r.reach(StateReady)
	r.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})
	r.requireHeld("the implementer's report was owed")
	return r
}

// requireHeld fails the test if any working copy was adopted or the tester was prompted while
// what holds its task (why) stood.
func (r *turnReportHold) requireHeld(why string) {
	r.t.Helper()
	if adoptions := r.calls("AdoptWorkingCopy"); len(adoptions) != 0 {
		r.t.Fatalf("adoptions = %+v while %s, want none", adoptions, why)
	}
	if prompts := r.prompts(); len(prompts) != 0 {
		r.t.Fatalf("prompts = %+v while %s, want the task held", prompts, why)
	}
}

// requireSent fails the test unless the working copy was adopted once, for the tester's App, and
// the tester was prompted with its task once.
func (r *turnReportHold) requireSent(when string) {
	r.t.Helper()
	if adoptions := r.calls("AdoptWorkingCopy"); len(adoptions) != 1 || adoptions[0].Identity != r.bot {
		r.t.Fatalf("adoptions = %+v %s, want one, for %v", adoptions, when, r.bot)
	}
	if prompts := r.prompts(); len(prompts) != 1 || prompts[0].Message != "test the branch" {
		r.t.Fatalf("prompts = %+v %s, want the tester's task once", prompts, when)
	}
}

// taskTimers is the kind of every timer armed for the pending task, and the arming sequence of
// the one due at the grace deadline, 0 for none. A task held before its adoption has no prompt out,
// so the hold's own timer is the one it can have.
func (r *turnReportHold) taskTimers() (kinds []TimerKind, graceSeq uint64) {
	r.m.mu.Lock()
	defer r.m.mu.Unlock()
	id := pendingID(r.m.claim.Pending)
	for kind, a := range r.m.timers {
		if a.deliveryID != id {
			continue
		}
		kinds = append(kinds, kind)
		if a.due.Equal(r.retryAt) {
			graceSeq = a.seq
		}
	}
	return kinds, graceSeq
}

// A claim whose turn has just ended may have started a job its session has not reported yet, so
// a phase task's adoption of the working copy its issue's roles share waits for that turn's
// report, or for the grace the daemon gives it to run out (AdoptionBackgroundHold.AwaitingReport).
// Nothing tells the waiting claim of either: the activity route wakes no claim, the holding agent
// may send nothing more, and the sweep can be a minute away. So the hold names the moment it lapses
// (RetryAt), and the machine decides the adoption again at that moment with no other event: no
// sweep, no turn's end elsewhere on the issue.
//
// The deadline is armed once: a wake before it reads the same deadline and keeps the timer. A
// report that comes first, and the wake that sends the task, end the hold and its timer with it.
// A report of work running has no deadline, so it holds the task with no timer, past the grace.
func TestAPhaseTaskHeldForATurnsReportIsAdoptedAtTheGraceDeadlineWithNoSweep(t *testing.T) {
	t.Run("the grace runs out", func(t *testing.T) {
		r := newTurnReportHold(t)
		_, graceSeq := r.taskTimers()
		if graceSeq == 0 {
			t.Errorf("no timer is armed for the held task at its grace deadline %s", r.retryAt)
		}
		r.must(IssueTurnEnded{Claim: testerToken})
		r.requireHeld("the grace had not run out")
		if _, again := r.taskTimers(); again != graceSeq {
			t.Errorf("the grace deadline's timer after a wake = sequence %d, want %d: the same deadline is armed once", again, graceSeq)
		}

		r.advance(r.retryAt.Sub(r.clock.Now()) - time.Nanosecond)
		r.requireHeld("the grace had a nanosecond left")
		r.advance(time.Nanosecond)
		r.requireSent("at the grace deadline, with no sweep and no wake")
		if _, still := r.taskTimers(); still != 0 {
			t.Errorf("a timer is still armed for the task at its grace deadline, sequence %d, want none once it fired", still)
		}
	})

	t.Run("the report comes first", func(t *testing.T) {
		r := newTurnReportHold(t)
		r.advance(reportGrace / 2)
		r.requireHeld("the grace had not run out")
		r.reported = true
		r.must(IssueTurnEnded{Claim: testerToken})
		r.requireSent("once the report came and a turn's end woke the task")
		if _, still := r.taskTimers(); still != 0 {
			t.Errorf("a timer is still armed for the task at its grace deadline, sequence %d, want it gone with the hold", still)
		}
	})

	t.Run("a report of work running", func(t *testing.T) {
		r := newTurnReportHold(t)
		r.running = true
		r.must(IssueTurnEnded{Claim: testerToken})
		r.requireHeld("the implementer reported work running")
		if kinds, _ := r.taskTimers(); len(kinds) != 0 {
			t.Errorf("timers armed for a task held by work running = %v, want none: the report has no deadline", kinds)
		}
		r.advance(reportGrace + time.Second)
		r.requireHeld("the implementer's reported work still ran past the grace")
	})
}
