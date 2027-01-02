package daemon

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type teardownRecorder struct {
	testing.TB
	deadline time.Time
	errors   []string
}

func (r *teardownRecorder) Deadline() (time.Time, bool) { return r.deadline, true }

func (r *teardownRecorder) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func TestAStopAtTeardownEndsAtTheTeardownDeadlineOrItsStageBound(t *testing.T) {
	t.Parallel()
	const rig = "the rig's own diagnostics"
	diagnose := func() string { return rig }

	t.Run("the teardown deadline or a shorter stage bound", func(t *testing.T) {
		t.Parallel()
		recorder := &teardownRecorder{TB: t, deadline: time.Now().Add(4*testwait.TeardownGrace + time.Minute)}
		teardown := recorder.deadline.Add(-testwait.TeardownGrace)
		for _, row := range []struct {
			name    string
			bound   time.Duration
			byBound bool
		}{
			{name: "no stage bound"},
			{name: "a stage bound past the teardown deadline", bound: time.Hour},
			{name: "a stage bound before it", bound: time.Second, byBound: true},
		} {
			before := time.Now()
			ctx, cancel := stopAtTeardownContext(recorder, row.bound)
			after := time.Now()
			end, ok := ctx.Deadline()
			cancel()
			switch {
			case !ok:
				t.Errorf("%s: the stop has no deadline", row.name)
			case row.byBound && (end.Before(before.Add(row.bound)) || end.After(after.Add(row.bound))):
				t.Errorf("%s: the stop ends at %s, not its bound of %s from its start", row.name, end.UTC().Format(time.RFC3339Nano), row.bound)
			case !row.byBound && !end.Equal(teardown):
				t.Errorf("%s: the stop ends at %s, not the teardown deadline %s", row.name, end.UTC().Format(time.RFC3339Nano), teardown.UTC().Format(time.RFC3339Nano))
			}
		}
	})

	t.Run("a run that returns past the ordinary cutoff", func(t *testing.T) {
		t.Parallel()
		margin := testwait.Margin()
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
		recorder := &teardownRecorder{TB: t, deadline: time.Now().Add(-time.Second)}
		done := make(chan error, 1)
		done <- nil
		awaitStopAtTeardown(recorder, 0, done, diagnose)
		if len(recorder.errors) != 0 {
			t.Errorf("a run already returned at an expired teardown deadline was reported: %q", recorder.errors)
		}
	})

	t.Run("the run's own error", func(t *testing.T) {
		t.Parallel()
		recorder := &teardownRecorder{TB: t, deadline: time.Now().Add(-time.Second)}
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
		recorder := &teardownRecorder{TB: t, deadline: time.Now().Add(-time.Second)}
		awaitStopAtTeardown(recorder, 0, make(chan error), diagnose)
		deadline := recorder.deadline.UTC().Format(time.RFC3339Nano)
		if len(recorder.errors) != 1 || !strings.Contains(recorder.errors[0], deadline) || !strings.Contains(recorder.errors[0], rig) {
			t.Errorf("a run that never returned was reported as %q, want one report naming its cleanup deadline %s and the rig's diagnostics", recorder.errors, deadline)
		}
	})
}

const replyOrderCopy = "LEGION_DAEMON_REPLY_ORDER_COPY"

var replyOrderLeads = regexp.MustCompile(`(?m)^reply order: wait (\S+) reply (\S+)$`)

func TestAReplyOutlivesAnOrdinaryWaitAndEndsBeforeItsTestsDeadline(t *testing.T) {
	t.Parallel()
	if os.Getenv(replyOrderCopy) != "" {
		deadline, bounded := t.Deadline()
		if !bounded {
			t.Fatal("the copy runs with no binary deadline")
		}
		wait, _ := testwait.Context(t).Deadline()
		replies, cancel := replyContext(t)
		defer cancel()
		reply, _ := replies.Deadline()
		_, _ = fmt.Printf("reply order: wait %s reply %s\n", deadline.Sub(wait), deadline.Sub(reply))
		return
	}
	const timeout = 40 * time.Second
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), self,
		"-test.run=^TestAReplyOutlivesAnOrdinaryWaitAndEndsBeforeItsTestsDeadline$", "-test.count=1", "-test.timeout="+timeout.String())
	cmd.Env = replyOrderCopyEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the copy under -test.timeout %s failed: %v\n%s", timeout, err, out)
	}
	match := replyOrderLeads.FindStringSubmatch(string(out))
	if match == nil {
		t.Fatalf("the copy under -test.timeout %s printed no reply order:\n%s", timeout, out)
	}
	wait, err := time.ParseDuration(match[1])
	if err != nil {
		t.Fatal(err)
	}
	reply, err := time.ParseDuration(match[2])
	if err != nil {
		t.Fatal(err)
	}
	if reply <= 0 || reply >= wait {
		t.Errorf("under -test.timeout %s an ordinary wait ends %s before the deadline and a reply %s before it; want the reply to end after the wait and before the deadline",
			timeout, wait, reply)
	}
}

func replyOrderCopyEnv() []string {
	var env []string
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		switch {
		case name == "XML_OUTPUT_FILE", name == "TEST_TIMEOUT", name == "TEST_PREMATURE_EXIT_FILE", name == "GO_TEST_RUN_FROM_BAZEL",
			strings.HasPrefix(name, "TESTBRIDGE_"), strings.HasPrefix(name, "LEGION_DEADLINE_"):
			continue
		}
		env = append(env, variable)
	}
	return append(env, replyOrderCopy+"=1")
}
