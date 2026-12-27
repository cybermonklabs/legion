package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// teardownRecorder gives a stop a deadline of its own and keeps the errors it reports, so a test
// can stand after the ordinary cutoff without changing the binary's -test.timeout.
type teardownRecorder struct {
	testing.TB
	deadline time.Time
	errors   []string
}

func (r *teardownRecorder) Deadline() (time.Time, bool) { return r.deadline, true }

func (r *teardownRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func TestAStopAtCleanupWaitsToTheTeardownDeadline(t *testing.T) {
	t.Parallel()
	margin := testwait.Margin()
	const rig = "the rig's own diagnostics"
	diagnose := func() string { return rig }

	t.Run("past the ordinary cutoff", func(t *testing.T) {
		t.Parallel()
		recorder := &teardownRecorder{TB: t, deadline: time.Now().Add(margin / 2)}
		done := make(chan error, 1)
		late := time.AfterFunc(min(200*time.Millisecond, margin/8), func() { done <- nil })
		defer late.Stop()
		awaitStopAtTeardown(recorder, 0, done, diagnose)
		if len(recorder.errors) != 0 {
			t.Errorf("a run that returned after the ordinary cutoff %s and before the teardown deadline was reported: %q",
				recorder.deadline.Add(-margin).UTC().Format(time.RFC3339Nano), recorder.errors)
		}
	})

	t.Run("a run already returned at an expired deadline", func(t *testing.T) {
		t.Parallel()
		recorder := &teardownRecorder{TB: t, deadline: time.Now()}
		done := make(chan error, 1)
		done <- nil
		awaitStopAtTeardown(recorder, 0, done, diagnose)
		if len(recorder.errors) != 0 {
			t.Errorf("a run already returned at an expired teardown deadline was reported: %q", recorder.errors)
		}
	})

	t.Run("the run's own error", func(t *testing.T) {
		t.Parallel()
		recorder := &teardownRecorder{TB: t, deadline: time.Now().Add(margin / 2)}
		done := make(chan error, 1)
		failed := errors.New("the run's own failure")
		done <- failed
		awaitStopAtTeardown(recorder, 0, done, diagnose)
		if len(recorder.errors) != 1 || !strings.Contains(recorder.errors[0], failed.Error()) {
			t.Errorf("a run that returned %q was reported as %q, want that error once", failed, recorder.errors)
		}
	})

	t.Run("a run that never returns", func(t *testing.T) {
		t.Parallel()
		recorder := &teardownRecorder{TB: t, deadline: time.Now().Add(400 * time.Millisecond)}
		awaitStopAtTeardown(recorder, 0, make(chan error), diagnose)
		if gaveUp := time.Now(); !gaveUp.Before(recorder.deadline) {
			t.Errorf("the stop gave up at %s, not before the test's deadline %s", gaveUp.UTC().Format(time.RFC3339Nano), recorder.deadline.UTC().Format(time.RFC3339Nano))
		}
		if len(recorder.errors) != 1 || !strings.Contains(recorder.errors[0], rig) {
			t.Errorf("a run that never returned was reported as %q, want one report with the rig's diagnostics", recorder.errors)
		}
	})

	t.Run("a stage bound shorter than the teardown deadline", func(t *testing.T) {
		t.Parallel()
		recorder := &teardownRecorder{TB: t, deadline: time.Now().Add(margin / 2)}
		bound := min(100*time.Millisecond, margin/16)
		began := time.Now()
		awaitStopAtTeardown(recorder, bound, make(chan error), diagnose)
		if waited := time.Since(began); waited >= margin/4 {
			t.Errorf("the stop under a stage bound of %s waited %s, as long as its teardown deadline allows", bound, waited)
		}
		if len(recorder.errors) != 1 {
			t.Errorf("a run that never returned within its stage bound was reported as %q, want one report", recorder.errors)
		}
	})
}

func TestAReplyOutlivesAnOrdinaryWaitAndEndsBeforeItsTestsDeadline(t *testing.T) {
	t.Parallel()
	wait, _ := testwait.Context(t).Deadline()
	replies, cancel := replyContext(t)
	defer cancel()
	reply, _ := replies.Deadline()
	if !wait.Before(reply) {
		t.Errorf("a reply ends at %s, not after an ordinary wait's end %s", reply.UTC().Format(time.RFC3339Nano), wait.UTC().Format(time.RFC3339Nano))
	}
	if deadline, bounded := t.Deadline(); bounded && !reply.Before(deadline) {
		t.Errorf("a reply ends at %s, not before the test's deadline %s", reply.UTC().Format(time.RFC3339Nano), deadline.UTC().Format(time.RFC3339Nano))
	}
}
