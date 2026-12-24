package main

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A boot that ends after the process's Log started stops the Log on its way out (startupState.exit),
// so the process exits with what the Log queued written: with the pprof port taken, startPprof
// refuses the start right after the Log's start, and the process exits 1 with the Log's first mark
// written. GOMAXPROCS=1 gives the Log's writer no processor beside the boot's, so an exit that
// skipped the stop would end the process before the writer wrote the mark.
func TestABootThatEndsAfterTheLogStartedWritesWhatTheLogQueued(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Env: map[string]string{
		"DISPATCH_PPROF_PORT": strconv.Itoa(refusedDispatchPort(t)),
		"GOMAXPROCS":          "1",
	}})
	p.WaitExit(t, "the start the taken pprof port refuses")
	out := p.Output.String()
	if code := p.Cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(out, "DISPATCH_PPROF_PORT: listen on") {
		t.Fatalf("Dispatch exited %d, want 1 refusing the taken pprof port:\n%s", code, out)
	}
	marks := 0
	for _, line := range eventLinesOf(out) {
		if line.fields["event"] == "envoy.mark" && line.fields["program"] == "dispatch" {
			marks++
		}
	}
	if marks != 1 {
		t.Fatalf("Dispatch wrote %d marks of its Log before the exit, want its first:\n%s", marks, out)
	}
}

// The test build whose stop TestASignalledStopExitsByItsBudgetWithStandardErrorHeld holds: its Log
// marks every heldLinesMarkEvery and its writer is held from the first mark on, so the marks wait
// behind the hold, and heldLinesGrace stands in for stopGrace as the runtime's grace (main's build
// settings; cmd/dispatch/BUILD.bazel declares the same build as dispatch_test_held_lines).
const (
	heldLinesMarkEvery = 100 * time.Millisecond
	heldLinesGrace     = 4 * time.Second
)

// heldLinesCommand is that build.
func heldLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-held-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + heldLinesMarkEvery.String() +
			" -X main.holdLinesBuild=on -X main.stopGraceBuild=" + heldLinesGrace.String(),
	}}
}

// heldStopTakes is how long after the signal the test lets Dispatch's own stop end, by letting the
// one request it holds in flight answer: long enough that a drain whose deadline counts the grace
// from the stop's end gives up past the grace, and at least half a second inside the grace, so the
// stop ends before the drain's deadline.
const heldStopTakes = 2 * time.Second

// A stop that SIGTERM begins exits within its budget of the signal however long standard error
// takes nothing: the Log's drain (stopLines) gives up half a second before the kill the signal's
// time fixes, however long the ordered stop took before it. The test build holds the Log's writer,
// as a standard error that takes nothing would, so the drain runs to that deadline, and a rename
// waiting on a lock the test holds keeps the ordered stop going for heldStopTakes after the signal.
func TestASignalledStopExitsByItsBudgetWithStandardErrorHeld(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Binary: cmdtest.BuildCommand(t, heldLinesCommand())})
	p.waitHealthy(t)
	key, artifactID := p.createIssue(t)
	// The issue's spec settles on its own timer, which would queue behind the lock too.
	waitForSettlementOwed(t, database, artifactID, false)
	holder := lockIssue(t, database, key)
	type answer struct {
		status int
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		status, err := p.renameIssue(key, "Renamed while the stop waits")
		answered <- answer{status, err}
	}()
	waitForRenameBehind(t, database, holder)
	signalled := p.Terminate(t)
	testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(signalled.Add(heldStopTakes)),
		"the ordered stop waits for the rename, which only the release of the lock below ends")
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("release the issue lock: %v", err)
	}
	testwait.Receive(t, "Dispatch to exit after SIGTERM with its Log's writer held", p.Exited)
	exited := time.Since(signalled)
	t.Logf("Dispatch exited %s after SIGTERM, its own stop held for %s of it", exited, heldStopTakes)
	if got := testwait.Receive(t, "the rename's answer", answered); got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the rename the ordered stop waited for answered %d (%v), want 200:\n%s", got.status, got.err, p.Output.String())
	}
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("Dispatch exited %d after SIGTERM, want 0 from its ordered stop:\n%s", code, p.Output.String())
	}
	if exited < heldLinesGrace-500*time.Millisecond {
		t.Fatalf("Dispatch exited %s after SIGTERM, before the last half second of its grace of %s: its Log's drain did not wait on the held writer:\n%s",
			exited, heldLinesGrace, p.Output.String())
	}
	if exited >= heldLinesGrace {
		t.Fatalf("Dispatch exited %s after SIGTERM, want within its grace of %s from the signal: its Log's drain ran past the kill:\n%s",
			exited, heldLinesGrace, p.Output.String())
	}
}
