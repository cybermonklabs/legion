package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestABootThatEndsAfterTheLogStartedWritesWhatTheLogQueued checks the first mark on a refused boot.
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

type keptLine struct {
	raw    string
	fields map[string]any
}

func eventLinesOf(output string) []keptLine {
	var lines []keptLine
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) != nil {
			continue
		}
		event, _ := fields["event"].(string)
		if _, stamped := fields["lifetime_id"]; !stamped || !strings.HasPrefix(event, "envoy.") {
			continue
		}
		lines = append(lines, keptLine{raw: line, fields: fields})
	}
	return lines
}

const (
	heldLinesMarkEvery = 100 * time.Millisecond
	heldLinesGrace     = 4 * time.Second
	soonerKillGrace    = 2 * time.Second
)

func heldLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-held-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + heldLinesMarkEvery.String() +
			" -X main.holdLinesBuild=on -X main.stopGraceBuild=" + heldLinesGrace.String(),
	}}
}

func soonerKillLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-sooner-kill-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + heldLinesMarkEvery.String() +
			" -X main.holdLinesBuild=on -X main.stopGraceBuild=" + soonerKillGrace.String() + " -X main.serveFailureBuild=on",
	}}
}

func failedServeLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-failed-serve-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + heldLinesMarkEvery.String() + " -X main.holdLinesBuild=on -X main.serveFailureBuild=on",
	}}
}

func heldStopLinesCommand() cmdtest.Command {
	return cmdtest.Command{Name: "envoy-dispatch-held-stop-lines", Flags: []string{
		"-tags", serverTag, "-ldflags",
		"-X main.eventMarkIntervalBuild=" + heldLinesMarkEvery.String() + " -X main.holdLinesBuild=on -X main.serveFailureBuild=on -X main.holdStopBuild=on",
	}}
}

const heldStopTakes = 2 * time.Second

// lateExit is how long after the drain's deadline a loaded machine may take to end the process.
// The write counted from the end of the ordered stop ends another half second later.
const lateExit = 1500 * time.Millisecond

// TestASignalledStopExitsByItsBudgetWithStandardErrorHeld measures the stop and its cleanup,
// all but the emptying of the diagnostic and stop-report queues, before the final Log drain, with
// standard error blocked from the first mark and legacy diagnostics writable.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break: the rename it releases at heldStopTakes, and the ordered stop after it, must end before the drain's deadline half a second before heldLinesGrace.
func TestASignalledStopExitsByItsBudgetWithStandardErrorHeld(t *testing.T) {
	database := storetest.Open(t)
	p, stderr := startDispatchWithHeldStandardError(t, databaseURLOf(t, database), heldLinesCommand())
	p.waitHealthy(t)
	answered, release := holdRename(t, p, database)
	signalled := p.Terminate(t)
	testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(signalled.Add(heldStopTakes)),
		"the ordered stop waits for the rename, which only the release of the lock below ends")
	release()
	testwait.Receive(t, "Dispatch to exit after SIGTERM with standard error held", p.Exited)
	exited := time.Since(signalled)
	stopped := p.loggedAt(t, `msg="`+stopEndedLine+`"`).Sub(signalled)
	t.Logf("Dispatch's ordered stop and deferred cleanup ended %s after SIGTERM; Dispatch exited after %s", stopped, exited)
	if stopped < heldStopTakes {
		t.Fatalf("Dispatch's whole stop ended %s after SIGTERM, before the rename's hold of %s:\n%s",
			stopped, heldStopTakes, p.Output.String())
	}
	if stopped > heldLinesGrace-500*time.Millisecond {
		t.Fatalf("Dispatch's whole stop ended %s after SIGTERM, want at least half a second before its grace of %s:\n%s",
			stopped, heldLinesGrace, p.Output.String())
	}
	if got := testwait.Receive(t, "the rename's answer", answered); got.err != nil || got.status != http.StatusOK {
		t.Fatalf("the rename the ordered stop waited for answered %d (%v), want 200:\n%s", got.status, got.err, p.Output.String())
	}
	if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("Dispatch exited %d after SIGTERM, want 0 from its ordered stop:\n%s", code, p.Output.String())
	}
	const drained = heldLinesGrace - 500*time.Millisecond
	if exited < drained {
		t.Fatalf("Dispatch exited %s after SIGTERM, before the last half second of its grace of %s: its Log's drain did not wait on held standard error:\n%s",
			exited, heldLinesGrace, p.Output.String())
	}
	if exited >= drained+lateExit {
		t.Fatalf("Dispatch exited %s after SIGTERM, want at most %s after the last half second of its grace of %s began: its Log's drain ran past that:\n%s",
			exited, lateExit, heldLinesGrace, p.Output.String())
	}
	requireStandardErrorStayedHeld(t, stderr)
}

const failedStopWrite = 5 * time.Second

// lateFailedExit is how long after the end its stop's causes set a loaded machine may take to end
// the process. Each row's times put every other end at least a second later than that.
const lateFailedExit = 2 * time.Second

// TestAStopAServeFailureBeganEndsItsWriteByTheFailureWithStandardErrorHeld checks that a Serve
// failure keeps its original drain deadline when SIGTERM arrives during the held rename request.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break, as TestASignalledStopExitsByItsBudgetWithStandardErrorHeld does: its rows run beside each other and no other test.
func TestAStopAServeFailureBeganEndsItsWriteByTheFailureWithStandardErrorHeld(t *testing.T) {
	for _, row := range []struct {
		name      string
		command   cmdtest.Command
		grace     time.Duration
		signalled time.Duration
		stopTakes time.Duration
		heldStop  bool
	}{
		{name: "the runtime's grace", command: failedServeLinesCommand(), grace: stopGrace, signalled: time.Second, stopTakes: 3 * time.Second},
		{name: "a grace whose kill comes sooner", command: soonerKillLinesCommand(), grace: soonerKillGrace, signalled: 500 * time.Millisecond, stopTakes: time.Second},
		{name: "a signal between the stop's window and its cancel", command: heldStopLinesCommand(), grace: stopGrace, stopTakes: 3 * time.Second, heldStop: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			p, stderr := startDispatchWithHeldStandardError(t, databaseURLOf(t, database), row.command)
			p.waitHealthy(t)
			answered, release := holdRename(t, p, database)
			if err := p.Cmd.Process.Signal(syscall.SIGUSR2); err != nil {
				t.Fatalf("send Dispatch SIGUSR2: %v", err)
			}
			const failureLine = `msg="dispatch: serve"`
			p.awaitLog(t, failureLine)
			failed := p.loggedAt(t, failureLine)
			const stopping = "the ordered stop the Serve failure began waits for the rename, which only the release of the lock below ends"
			if row.heldStop {
				p.awaitLog(t, `msg="`+stopHeldLine+`"`)
			} else {
				testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(failed.Add(row.signalled)), stopping)
			}
			signalled := p.Terminate(t)
			testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(failed.Add(row.stopTakes)), stopping)
			release()
			testwait.Receive(t, "Dispatch to exit after its Serve failure and SIGTERM with standard error held", p.Exited)
			exited := time.Now()
			out := p.Output.String()
			if got := testwait.Receive(t, "the rename's answer", answered); got.err != nil || got.status != http.StatusOK {
				t.Fatalf("the rename the ordered stop waited for answered %d (%v), want 200:\n%s", got.status, got.err, out)
			}
			if code := p.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Fatalf("Dispatch exited %d, want 1 from the Serve failure its closed socket made:\n%s", code, out)
			}
			var opened, closed githubrate.Receipt
			for line := range strings.Lines(out) {
				var receipt githubrate.Receipt
				if json.Unmarshal([]byte(line), &receipt) != nil || receipt.Schema != githubrate.ReceiptSchema {
					continue
				}
				switch receipt.Kind {
				case "open":
					opened = receipt
				case "close":
					closed = receipt
				}
			}
			if opened.Instance == "" || opened.Instance != closed.Instance || closed.Sequence <= opened.Sequence {
				t.Errorf("the forced exit lost its receipt close: open %+v, close %+v:\n%s", opened, closed, out)
			}
			if !strings.Contains(out, `level=WARN msg="dispatch: /metrics ends with the server's listener"`) {
				t.Errorf("the closed listener did not report its failed metrics handover:\n%s", out)
			}
			t.Logf("Dispatch exited %s after its Serve failure and %s after SIGTERM", exited.Sub(failed), exited.Sub(signalled))
			end := failed.Add(failedStopWrite)
			if kill := signalled.Add(row.grace - 500*time.Millisecond); kill.Before(end) {
				end = kill
			}
			if exited.Before(end) {
				t.Fatalf("Dispatch exited %s after its Serve failure, before the end its stop's causes set, %s after it: its Log's drain did not wait on held standard error:\n%s",
					exited.Sub(failed), end.Sub(failed), out)
			}
			if !exited.Before(end.Add(lateFailedExit)) {
				t.Fatalf("Dispatch exited %s after its Serve failure, want at most %s after the end its stop's causes set, %s after the failure: its Log's write ran past that end:\n%s",
					exited.Sub(failed), lateFailedExit, end.Sub(failed), out)
			}
			requireStandardErrorStayedHeld(t, stderr)
		})
	}
}

func startDispatchWithHeldStandardError(t *testing.T, databaseURL string, command cmdtest.Command) (*dispatchProcess, *os.File) {
	t.Helper()
	read, write, err := eventlinetest.FullPipe()
	t.Cleanup(func() {
		if read != nil {
			_ = read.Close()
		}
		if write != nil {
			_ = write.Close()
		}
	})
	if err != nil {
		t.Fatalf("fill Dispatch's standard-error pipe: %v", err)
	}
	p := startDispatchProcessWith(t, databaseURL, dispatchOptions{
		Binary:     cmdtest.BuildCommand(t, command),
		HeldStderr: write,
	})
	return p, read
}

func requireStandardErrorStayedHeld(t *testing.T, read *os.File) {
	t.Helper()
	written, err := io.ReadAll(read)
	if err != nil {
		t.Fatalf("read Dispatch's standard-error pipe after exit: %v", err)
	}
	if len(written) == 0 || len(bytes.Trim(written, "\x00")) != 0 {
		t.Fatalf("Dispatch's full standard-error pipe changed before exit, want only its original fill bytes: %q", written)
	}
}

type renameAnswer struct {
	status int
	err    error
}

func holdRename(t *testing.T, p *dispatchProcess, database *store.Store) (<-chan renameAnswer, func()) {
	t.Helper()
	key, artifactID := p.createIssue(t)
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

func waitForRenameBehind(t *testing.T, database *store.Store, holder pgx.Tx) uint32 {
	t.Helper()
	return storetest.WaitForSessionBehind(t, database, holder, core.IssuePatchApplicationName, store.OwnerLockStatement)
}
