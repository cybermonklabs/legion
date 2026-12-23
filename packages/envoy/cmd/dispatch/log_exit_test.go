package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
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

// The test build whose stop TestASignalledStopExitsByItsBudgetWithStandardErrorHeld holds: it
// writes its own logs to standard output, so standard error carries the Log's lines alone, and
// its Log's drain after a signal keeps within heldLinesGrace, under the 5 s eventline.Stop waits
// from the drain's own start (main's build settings; cmd/dispatch/BUILD.bazel declares the same
// build as dispatch_test_held_lines).
const heldLinesGrace = 4 * time.Second

// heldLinesCommand is that build.
func heldLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-held-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.serverLogsBuild=stdout -X main.stopGraceBuild=" + heldLinesGrace.String(),
	}}
}

// A stop that SIGTERM begins exits within its budget of the signal however long standard error
// takes nothing: the Log's drain (stopLines) gives up exitAfterLines before the budget has passed
// since the signal. Standard error is full from the process's start, so the Log's first mark and
// every line after it wait in its queue, and the drain runs to its deadline.
func TestASignalledStopExitsByItsBudgetWithStandardErrorHeld(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	p := startDispatchProcessWith(t, databaseURLOf(t, database), dispatchOptions{
		Binary: onHeldStandardError(t, cmdtest.BuildCommand(t, heldLinesCommand())),
	})
	p.waitHealthy(t)
	signalled := p.Terminate(t)
	testwait.Receive(t, "Dispatch to exit after SIGTERM with its standard error held", p.Exited)
	exited := time.Since(signalled)
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("Dispatch exited %d after SIGTERM, want 0 from its ordered stop:\n%s", code, p.Output.String())
	}
	if deadline := heldLinesGrace - exitAfterLines; exited < deadline {
		t.Fatalf("Dispatch exited %s after SIGTERM, before its Log's drain reached its deadline %s after the signal: the drain found standard error taking its lines:\n%s",
			exited, deadline, p.Output.String())
	}
	if exited >= heldLinesGrace {
		t.Fatalf("Dispatch exited %s after SIGTERM, want within its stop budget of %s: its Log's drain waited past the budget on the held standard error:\n%s",
			exited, heldLinesGrace, p.Output.String())
	}
}

// onHeldStandardError is a command that runs binary, with its arguments, on a standard error that
// takes nothing: a FIFO the test fills and keeps open for reading, unread, until the test ends, so
// a write to it waits rather than fails.
func onHeldStandardError(t *testing.T, binary string) string {
	t.Helper()
	dir := t.TempDir()
	fifo := filepath.Join(dir, "stderr")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("make the FIFO of the held standard error: %v", err)
	}
	reader, err := syscall.Open(fifo, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open the held standard error for reading: %v", err)
	}
	t.Cleanup(func() { _ = syscall.Close(reader) })
	writer, err := syscall.Open(fifo, syscall.O_WRONLY|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		t.Fatalf("open the held standard error for writing: %v", err)
	}
	// A write the FIFO has no room for whole fails, so writes of one byte fill the room that writes
	// of a page leave.
	for _, size := range []int{4096, 1} {
		chunk := make([]byte, size)
		for {
			_, err := syscall.Write(writer, chunk)
			if errors.Is(err, syscall.EAGAIN) {
				break
			}
			if err != nil {
				t.Fatalf("fill the held standard error: %v", err)
			}
		}
	}
	if err := syscall.Close(writer); err != nil {
		t.Fatalf("close the test's writing end of the held standard error: %v", err)
	}
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'" }
	command := filepath.Join(dir, "on-held-stderr")
	script := fmt.Sprintf("#!/bin/sh\nexec %s \"$@\" 2>%s\n", quote(binary), quote(fifo))
	if err := testexec.WriteFile(command, []byte(script), 0o700); err != nil {
		t.Fatalf("write the command that runs %s on the held standard error: %v", binary, err)
	}
	return command
}
