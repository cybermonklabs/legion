package testwait

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

const delayedTestMain = "LEGION_TESTWAIT_DELAYED_TEST_MAIN"

var delayedTestDeadline time.Time

func TestMain(m *testing.M) {
	if os.Getenv(delayedTestMain) == "" {
		os.Exit(m.Run())
	}
	time.Sleep(100 * time.Millisecond)
	code := m.Run()
	if got, want := TeardownDeadline(), delayedTestDeadline.Add(TeardownGrace); delayedTestDeadline.IsZero() || !got.Equal(want) {
		fmt.Fprintf(os.Stderr, "post-TestMain teardown deadline = %s, want testing.T's deadline plus grace: %s\n", got, want)
		os.Exit(1)
	}
	os.Exit(code)
}

func TestTeardownUsesGoDeadlineAfterTestMainSetup(t *testing.T) {
	t.Parallel()
	if os.Getenv(delayedTestMain) != "" {
		var ok bool
		delayedTestDeadline, ok = t.Deadline()
		if !ok {
			t.Fatal("the subprocess ran without a Go test deadline")
		}
		ctx, cancel := TeardownContext(t)
		defer cancel()
		if ctx.Err() != nil {
			t.Fatalf("in-test teardown context ended early: %v", ctx.Err())
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestTeardownUsesGoDeadlineAfterTestMainSetup$", "-test.timeout=2s")
	cmd.Env = append(os.Environ(), delayedTestMain+"=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup before m.Run followed by teardown: %v\n%s", err, output)
	}
}
