package fake

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.IssueSleeper = (*Runtime)(nil)

// issueSleep is what the fake records of an issue's sleep: it outlives a daemon that a test starts again over
// the same fake, as the runtime's own record does.
type issueSleep struct {
	transition string
	asleep     bool
	deadline   time.Time
}

// ErrSuspendUnanswered is what SleepIssue answers after FailSleepIssueUnanswered: the pod went to sleep, and the
// answer was lost.
var ErrSuspendUnanswered = errors.New("the suspend of the pod got no answer")

func (r *Runtime) sleepOf(issue string) issueSleep {
	if r.sleeps == nil {
		r.sleeps = map[string]issueSleep{}
	}
	return r.sleeps[issue]
}

// FailSleepIssue makes each SleepIssue answer err, as a runtime that refuses it does.
func (r *Runtime) FailSleepIssue(err error) { r.fail("SleepIssue", err) }

// FailSleepIssueUnanswered makes each SleepIssue put the pod to sleep and answer ErrSuspendUnanswered, as a suspend
// whose answer was lost does.
func (r *Runtime) FailSleepIssueUnanswered(on bool) {
	var err error
	if on {
		err = ErrSuspendUnanswered
	}
	r.fail("SleepIssueUnanswered", err)
}

// FailRecordIssueSleep makes each RecordIssueSleep answer err.
func (r *Runtime) FailRecordIssueSleep(err error) { r.fail("RecordIssueSleep", err) }

// FailWakeIssue makes each WakeIssue answer err, and wake nothing.
func (r *Runtime) FailWakeIssue(err error) { r.fail("WakeIssue", err) }

// HoldSleepIssue runs hold inside each SleepIssue, after its record and before it asks the order's Proceed: the last
// moment before the suspend is sent.
func (r *Runtime) HoldSleepIssue(hold func(issue string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdSleep = hold
}

// HoldSuspend runs hold inside each SleepIssue after the order's Proceed, while the suspend runs.
func (r *Runtime) HoldSuspend(hold func(issue string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdSuspend = hold
}

// IssueAsleep says whether the fake's pod of the issue sleeps, and known whether the issue has a pod at all
// (ScriptIssuePod): an issue without one sleeps no more than it runs, so a test reads both.
func (r *Runtime) IssueAsleep(issue string) (asleep, known bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).asleep, r.issuePods[issue] != ""
}

// IssueTransition is the transition recorded for the issue that has not ended.
func (r *Runtime) IssueTransition(issue string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).transition
}

// IssueDeadline is the deadline recorded with the issue's sleep.
func (r *Runtime) IssueDeadline(issue string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).deadline
}

// ScriptIssueSleep records an issue asleep or in a transition, as a daemon that stopped left it.
func (r *Runtime) ScriptIssueSleep(sleep runtime.IssueSleep) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sleepOf(sleep.Issue)
	r.sleeps[sleep.Issue] = issueSleep{transition: sleep.Transition, asleep: sleep.Asleep, deadline: sleep.Deadline}
}

func (r *Runtime) RecordIssueSleep(_ context.Context, issue, transition string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "RecordIssueSleep", Issue: issue})
	if err := r.failures["RecordIssueSleep"]; err != nil {
		return err
	}
	sleep := r.sleepOf(issue)
	if sleep.asleep {
		return fmt.Errorf("the pod of %s already sleeps", issue)
	}
	r.sleeps[issue] = issueSleep{transition: transition}
	return nil
}

func (r *Runtime) SleepIssue(_ context.Context, issue string, order runtime.SleepOrder) error {
	r.mu.Lock()
	hold, during := r.holdSleep, r.holdSuspend
	pod, live := r.podNow(r.issuePods[issue])
	if r.issuePods[issue] == "" || !live {
		pod = ""
	}
	r.calls = append(r.calls, Call{Method: "SleepIssue", Issue: issue, PodUID: pod})
	r.mu.Unlock()
	if hold != nil {
		hold(issue)
	}
	if pod == "" {
		return fmt.Errorf("%w: %s has no live pod", runtime.ErrSleepRefused, issue)
	}
	if order.Proceed != nil {
		if err := order.Proceed(pod); err != nil {
			return fmt.Errorf("%w: %w", runtime.ErrSleepRefused, err)
		}
	}
	if during != nil {
		during(issue)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sleep := r.sleepOf(issue)
	if err := r.failures["SleepIssue"]; err != nil {
		return fmt.Errorf("%w: %w", runtime.ErrSleepRefused, err)
	}
	if sleep.transition != order.Transition {
		return fmt.Errorf("%w: the transition of %s is %q, not %q", runtime.ErrSleepRefused, issue, sleep.transition, order.Transition)
	}
	r.calls = append(r.calls, Call{Method: "SuspendPod", Issue: issue, PodUID: pod})
	if err := r.failures["SleepIssueUnanswered"]; err != nil {
		r.sleeps[issue] = issueSleep{transition: order.Transition, asleep: true, deadline: order.Deadline}
		return err
	}
	r.sleeps[issue] = issueSleep{asleep: true, deadline: order.Deadline}
	return nil
}

func (r *Runtime) MarkIssueAwake(_ context.Context, issue string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "MarkIssueAwake", Issue: issue})
	r.sleepOf(issue)
	delete(r.sleeps, issue)
	return nil
}

func (r *Runtime) WakeIssue(_ context.Context, issue string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, Call{Method: "WakeIssue", Issue: issue})
	if err := r.failures["WakeIssue"]; err != nil {
		return err
	}
	r.sleepOf(issue)
	delete(r.sleeps, issue)
	return nil
}

func (r *Runtime) IssueSleeps(context.Context) ([]runtime.IssueSleep, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.failures["IssueSleeps"]; err != nil {
		return nil, err
	}
	var out []runtime.IssueSleep
	for issue, sleep := range r.sleeps {
		if sleep.asleep || sleep.transition != "" {
			out = append(out, runtime.IssueSleep{Issue: issue, Transition: sleep.transition, Asleep: sleep.asleep && sleep.transition == "",
				Deadline: sleep.deadline})
		}
	}
	slices.SortFunc(out, func(a, b runtime.IssueSleep) int {
		switch {
		case a.Issue < b.Issue:
			return -1
		case a.Issue > b.Issue:
			return 1
		}
		return 0
	})
	return out, nil
}

// FailIssueSleeps makes each IssueSleeps answer err.
func (r *Runtime) FailIssueSleeps(err error) { r.fail("IssueSleeps", err) }
