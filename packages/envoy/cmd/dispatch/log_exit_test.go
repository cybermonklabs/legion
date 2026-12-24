package main

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// behind the hold, heldLinesGrace stands in for stopGrace as the runtime's grace, and SIGUSR2 closes
// the socket the server is served on (main's build settings; cmd/dispatch/BUILD.bazel declares the
// same build as dispatch_test_held_lines).
const (
	heldLinesMarkEvery = 100 * time.Millisecond
	heldLinesGrace     = 4 * time.Second
)

// heldLinesCommand is that build.
func heldLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-held-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + heldLinesMarkEvery.String() +
			" -X main.holdLinesBuild=on -X main.stopGraceBuild=" + heldLinesGrace.String() + " -X main.serveFailureBuild=on",
	}}
}

// failedServeLinesCommand is the held-lines build with the runtime's own grace, stopGrace, in place
// of heldLinesGrace (cmd/dispatch/BUILD.bazel declares the same build as
// dispatch_test_failed_serve_lines).
func failedServeLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-failed-serve-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + heldLinesMarkEvery.String() + " -X main.holdLinesBuild=on -X main.serveFailureBuild=on",
	}}
}

// heldStopTakes is how long after the signal the test lets Dispatch's own stop end, by letting the
// one request it holds in flight answer: long enough that a drain whose deadline counts the grace
// from the stop's end gives up past the grace, and at least half a second inside the grace, so the
// stop ends before the drain's deadline.
const heldStopTakes = 2 * time.Second

// A stop that SIGTERM begins exits within its budget of the signal however long standard error
// takes nothing: the Log's drain (eventline.StopWindow.StopLog) gives up half a second before the
// kill the signal's time fixes, however long the ordered stop took before it. The test build holds
// the Log's writer, as a standard error that takes nothing would, so the drain runs to that
// deadline, and a rename waiting on a lock the test holds keeps the ordered stop going for
// heldStopTakes after the signal.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break: the rename it releases at heldStopTakes, and the ordered stop after it, must end before the drain's deadline half a second before heldLinesGrace.
func TestASignalledStopExitsByItsBudgetWithStandardErrorHeld(t *testing.T) {
	database := storetest.Open(t)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Binary: cmdtest.BuildCommand(t, heldLinesCommand())})
	p.waitHealthy(t)
	answered, release := holdRename(t, p, database)
	signalled := p.Terminate(t)
	testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(signalled.Add(heldStopTakes)),
		"the ordered stop waits for the rename, which only the release of the lock below ends")
	release()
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

// failedStopWrite is how long the Log's write of a stop no signal began may last from that stop's
// start (eventline.StopWindow.Begin).
const failedStopWrite = 5 * time.Second

// A stop that a Serve failure began writes what the Log holds queued until failedStopWrite after the
// failure at the latest, and a SIGTERM a second into its ordered stop can only bring that end
// sooner, to half a second before the kill the signal fixes. Under the runtime's own grace the
// write ends failedStopWrite after the failure, not in the signal's window; under the held-lines
// build's shorter grace it ends half a second before that kill, before failedStopWrite has passed.
// The build's SIGUSR2 closes the socket the server is served on, which ends Serve with an error; a
// rename waiting on a lock the test holds keeps the ordered stop going until heldStopTakes after the
// failure, past the signal; and the Log's writer is held, so the write runs to its end.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break, as TestASignalledStopExitsByItsBudgetWithStandardErrorHeld does: its two rows run beside each other and no other test.
func TestAStopAServeFailureBeganEndsItsWriteByTheFailureWithStandardErrorHeld(t *testing.T) {
	for _, row := range []struct {
		name    string
		command cmdtest.Command
		grace   time.Duration
	}{
		{name: "the runtime's grace", command: failedServeLinesCommand(), grace: stopGrace},
		{name: "a grace whose kill comes sooner", command: heldLinesCommand(), grace: heldLinesGrace},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{Binary: cmdtest.BuildCommand(t, row.command)})
			p.waitHealthy(t)
			answered, release := holdRename(t, p, database)
			sent := time.Now()
			if err := p.Cmd.Process.Signal(syscall.SIGUSR2); err != nil {
				t.Fatalf("send Dispatch SIGUSR2: %v", err)
			}
			const stopping = "the ordered stop the Serve failure began waits for the rename, which only the release of the lock below ends"
			testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(sent.Add(time.Second)), stopping)
			signalled := p.Terminate(t)
			testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(sent.Add(heldStopTakes)), stopping)
			release()
			testwait.Receive(t, "Dispatch to exit after its Serve failure and SIGTERM with its Log's writer held", p.Exited)
			exited := time.Now()
			out := p.Output.String()
			if got := testwait.Receive(t, "the rename's answer", answered); got.err != nil || got.status != http.StatusOK {
				t.Fatalf("the rename the ordered stop waited for answered %d (%v), want 200:\n%s", got.status, got.err, out)
			}
			if code := p.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Fatalf("Dispatch exited %d, want 1 from the Serve failure its closed socket made:\n%s", code, out)
			}
			// The failure's own line, which Dispatch writes just before the cancel that begins the
			// window, and not the send of SIGUSR2, which the failure follows by however long the
			// signal and Serve's error take to arrive. No line marks the SIGTERM's arrival, so its
			// kill counts from the send.
			failed := p.loggedAt(t, `msg="dispatch: serve"`)
			t.Logf("Dispatch exited %s after its Serve failure and %s after SIGTERM", exited.Sub(failed), exited.Sub(signalled))
			end := failed.Add(failedStopWrite)
			if kill := signalled.Add(row.grace - 500*time.Millisecond); kill.Before(end) {
				end = kill
			}
			if exited.Before(end) {
				t.Fatalf("Dispatch exited %s after its Serve failure, before the end its stop's causes set, %s after it: its Log's drain did not wait on the held writer:\n%s",
					exited.Sub(failed), end.Sub(failed), out)
			}
			if !exited.Before(end.Add(500 * time.Millisecond)) {
				t.Fatalf("Dispatch exited %s after its Serve failure, want within half a second of the end its stop's causes set, %s after it: its Log's write ran past that end:\n%s",
					exited.Sub(failed), end.Sub(failed), out)
			}
		})
	}
}

// renameAnswer is the answer of the rename holdRename holds in flight.
type renameAnswer struct {
	status int
	err    error
}

// holdRename sends p a rename of an issue whose spec has settled, which waits on a lock of the issue
// the test holds, and answers the rename's answer and the release of that lock, which lets the
// rename, and an ordered stop that waits for it, go on.
func holdRename(t *testing.T, p *dispatchProcess, database *store.Store) (<-chan renameAnswer, func()) {
	t.Helper()
	key, artifactID := p.createIssue(t)
	// The issue's spec settles on its own timer, which would queue behind the lock too.
	waitForSettlementOwed(t, database, artifactID, false)
	holder := lockIssue(t, database, key)
	answered := make(chan renameAnswer, 1)
	go func() {
		status, err := p.renameIssue(key, "Renamed while the stop waits")
		answered <- renameAnswer{status, err}
	}()
	waitForRenameBehind(t, database, holder)
	return answered, func() {
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("release the issue lock: %v", err)
		}
	}
}
