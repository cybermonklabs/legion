package fake

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

var _ runtime.IssueSleeper = (*Runtime)(nil)

// issueSleep is what the fake records of an issue's sleep: it outlives a daemon that a test starts again over
// the same fake, as the runtime's own record does.
type issueSleep struct {
	transition string
	asleep     bool
}

func (r *Runtime) sleepOf(issue string) issueSleep {
	if r.sleeps == nil {
		r.sleeps = map[string]issueSleep{}
	}
	return r.sleeps[issue]
}

// FailSleepIssue makes each SleepIssue answer err, as a runtime that refuses it does.
func (r *Runtime) FailSleepIssue(err error) { r.fail("SleepIssue", err) }

// FailRecordIssueSleep makes each RecordIssueSleep answer err.
func (r *Runtime) FailRecordIssueSleep(err error) { r.fail("RecordIssueSleep", err) }

// HoldSleepIssue runs hold inside each SleepIssue, before the issue sleeps.
func (r *Runtime) HoldSleepIssue(hold func(issue string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holdSleep = hold
}

// IssueAsleep says whether the fake's pod of the issue sleeps.
func (r *Runtime) IssueAsleep(issue string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).asleep
}

// IssueTransition is the transition recorded for the issue that has not ended.
func (r *Runtime) IssueTransition(issue string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sleepOf(issue).transition
}

// ScriptIssueSleep records an issue asleep or in a transition, as a daemon that stopped left it.
func (r *Runtime) ScriptIssueSleep(sleep runtime.IssueSleep) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sleepOf(sleep.Issue)
	r.sleeps[sleep.Issue] = issueSleep{transition: sleep.Transition, asleep: sleep.Asleep}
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

func (r *Runtime) SleepIssue(_ context.Context, issue, transition string) error {
	r.mu.Lock()
	hold := r.holdSleep
	r.calls = append(r.calls, Call{Method: "SleepIssue", Issue: issue})
	r.mu.Unlock()
	if hold != nil {
		hold(issue)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sleep := r.sleepOf(issue)
	if err := r.failures["SleepIssue"]; err != nil {
		return fmt.Errorf("%w: %w", runtime.ErrSleepRefused, err)
	}
	if sleep.transition != transition {
		return fmt.Errorf("the transition of %s is %q, not %q", issue, sleep.transition, transition)
	}
	r.sleeps[issue] = issueSleep{asleep: true}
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
	var out []runtime.IssueSleep
	for issue, sleep := range r.sleeps {
		if sleep.asleep || sleep.transition != "" {
			out = append(out, runtime.IssueSleep{Issue: issue, Transition: sleep.transition, Asleep: sleep.asleep})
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
