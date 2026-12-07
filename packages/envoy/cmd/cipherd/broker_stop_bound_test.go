package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const (
	// unstoppableChildEnv has TestARowThatFailsBesideABrokerThatWillNotStopChild run
	// (testwait.RunChild).
	unstoppableChildEnv = "CIPHERD_UNSTOPPABLE_BROKER_CHILD"

	// unstoppableChildGuard is the child's -timeout (testwait.RunChild). It is under stopGrace's
	// 90 s, so a cleanup that waited out stopGrace would meet the alarm. The child's wait for its
	// stand-in's first line gives up the margin (30 s) short of it, 30 s in; the child fails once
	// that line is there, and its cleanup's wait then ends testwait.CleanupShare (10 s) short of
	// the deadline, about 50 s in (the parent took 50.04 s in an issue pod), which leaves the kill
	// and the report those 10 s.
	unstoppableChildGuard = time.Minute

	// unstoppableReady is the line the stand-in broker writes once it ignores SIGTERM.
	unstoppableReady = "stand-in broker: ignoring SIGTERM"

	// unstoppableBroker is the stand-in broker: a script that ignores SIGTERM, says so, and execs a
	// sleep past any guard, which keeps the signal ignored (exec passes an ignored signal on), so
	// only a kill ends it.
	unstoppableBroker = "#!/bin/sh\ntrap '' TERM\necho '" + unstoppableReady + "'\nexec sleep 600\n"

	// unstoppableFailure is the child's own failure, which the parent reads.
	unstoppableFailure = "the row fails beside a broker that ignores SIGTERM"

	// unstoppableKilled is what the child logs once its cleanups have ended the stand-in: the
	// kill of cmdtest's cleanup, the SIGTERM having ended nothing.
	unstoppableKilled = "the stand-in broker ended: signal: killed"
)

// A row that fails beside a broker that will not stop still fails by name before the test binary's
// deadline: startBroker's cleanup waits for the broker it signalled only until what that deadline
// leaves less testwait.CleanupShare (stopWait), and cmdtest's cleanup then kills it. The child
// (TestARowThatFailsBesideABrokerThatWillNotStopChild) starts a stand-in broker that ignores
// SIGTERM and fails, under a -timeout of unstoppableChildGuard, under stopGrace. A cleanup that
// waited out stopGrace would hold the child to that -timeout, where go test's alarm prints
// `panic: test timed out` and no `--- FAIL:` line, so nothing names the row that failed.
func TestARowThatFailsBesideABrokerThatWillNotStopFailsByNameBeforeTheDeadline(t *testing.T) {
	t.Parallel()
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], unstoppableChildGuard, "^TestARowThatFailsBesideABrokerThatWillNotStopChild$", unstoppableChildEnv+"=1")
	output := stdout + stderr
	if err == nil {
		t.Fatalf("the child was meant to fail; it passed:\n%s", output)
	}
	if strings.Contains(output, "panic: test timed out") {
		t.Fatalf("the child's cleanup waited for a broker that ignores SIGTERM until its -timeout (%s), whose alarm names no failed test:\n%s", unstoppableChildGuard, output)
	}
	for _, want := range []string{"--- FAIL: TestARowThatFailsBesideABrokerThatWillNotStopChild (", unstoppableFailure, unstoppableKilled} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("the child's output has no %q: it did not fail by name with its stand-in broker killed:\n%s", want, output)
		}
	}
}

// TestARowThatFailsBesideABrokerThatWillNotStopChild is the child of
// TestARowThatFailsBesideABrokerThatWillNotStopFailsByNameBeforeTheDeadline: it starts a stand-in
// broker that ignores SIGTERM (unstoppableBroker), waits until the stand-in says so, and fails, and
// once its cleanups have ended the stand-in it logs how the stand-in ended. It runs only when the
// parent re-executes this binary.
func TestARowThatFailsBesideABrokerThatWillNotStopChild(t *testing.T) {
	t.Parallel()
	if os.Getenv(unstoppableChildEnv) == "" {
		t.Skip(unstoppableChildEnv + " is not set: this test is the child of TestARowThatFailsBesideABrokerThatWillNotStopFailsByNameBeforeTheDeadline")
	}
	standIn := filepath.Join(t.TempDir(), "broker")
	if err := testexec.WriteFile(standIn, []byte(unstoppableBroker), 0o700); err != nil {
		t.Fatal(err)
	}
	var broker *brokerProcess
	// Registered before startBroker's cleanups, so it runs after them, the kill's included.
	t.Cleanup(func() {
		if broker != nil {
			t.Logf("the stand-in broker ended: %v", broker.Cmd.ProcessState)
		}
	})
	broker = startBroker(t, brokerOptions{Binary: standIn, NoWaitForListening: true})
	broker.WaitForOutput(t, unstoppableReady)
	t.Fatal(unstoppableFailure)
}
