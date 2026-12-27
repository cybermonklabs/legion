package gcp

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const scriptTimeout = 2 * time.Minute

func scriptContext(t testing.TB) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(untilTheTestDeadline(t), scriptTimeout)
	t.Cleanup(cancel)
	return ctx
}

func untilTheTestDeadline(t testing.TB) context.Context {
	t.Helper()
	deadline, ok := t.(interface{ Deadline() (time.Time, bool) })
	if !ok {
		return t.Context()
	}
	at, set := deadline.Deadline()
	if !set {
		return t.Context()
	}
	ctx, cancel := context.WithDeadline(t.Context(), at.Add(-testwait.Margin()))
	t.Cleanup(cancel)
	return ctx
}

func shellCommand(t testing.TB, args ...string) *exec.Cmd {
	t.Helper()
	return shellCommandIn(t, scriptContext(t), scriptTimeout.String()+", or "+testwait.Margin().String()+" before go test's -timeout", args...)
}

func shellCommandUntilTheTestDeadline(t testing.TB, args ...string) *exec.Cmd {
	t.Helper()
	return shellCommandIn(t, untilTheTestDeadline(t), testwait.Margin().String()+" before go test's -timeout", args...)
}

func shellCommandUntilTheTestEnds(t testing.TB, args ...string) *exec.Cmd {
	t.Helper()
	return shellCommandIn(t, t.Context(), "the test's end", args...)
}

func shellCommandIn(t testing.TB, ctx context.Context, bound string, args ...string) *exec.Cmd {
	t.Helper()
	shell := strings.Fields(os.Getenv("ENVOY_TEST_SHELL"))
	if len(shell) == 0 {
		shell = []string{"/bin/sh"}
	}
	cmd := exec.CommandContext(ctx, shell[0], append(shell[1:], args...)...)
	cmd.Cancel = func() error {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			t.Errorf("%s ran past its deadline (%s) and was killed: %s", shell[0], bound, scriptHead(args))
		}
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = 5 * time.Second
	return cmd
}

func scriptHead(args []string) string {
	words := make([]string, len(args))
	for i, arg := range args {
		line, _, cut := strings.Cut(arg, "\n")
		if len(line) > 120 {
			line, cut = line[:120], true
		}
		if cut {
			line += " …"
		}
		words[i] = line
	}
	return strings.Join(words, " ")
}

func killedBySignal(cmd *exec.Cmd) bool {
	return cmd.ProcessState != nil && !cmd.ProcessState.Exited()
}

// A shell this package starts keeps the time its test still holds: the margin is testwait's, which
// falls with the test binary's own -test.timeout rather than staying at 30 s. A fixed 30 s takes
// the second half of a 60 s target's budget, so a run that is slow rather than out of time is
// refused every shell it starts after that.
func TestAShellIsBoundByTestwaitsMargin(t *testing.T) {
	t.Parallel()
	at, set := t.Deadline()
	if !set {
		t.Fatal("this test reads go test's -timeout, which every Bazel run of it sets")
	}
	bound, ok := untilTheTestDeadline(t).Deadline()
	if !ok {
		t.Fatal("a shell of a test that has a deadline takes one of its own")
	}
	if want := at.Add(-testwait.Margin()); !bound.Equal(want) {
		t.Errorf("a shell stops at %s, want %s, which is testwait's margin of %s before the test binary's deadline",
			bound.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano), testwait.Margin())
	}
	if left := time.Until(bound); left <= 0 {
		t.Errorf("a shell started now has %s, so the margin leaves none of the budget for the work", left)
	}
}
