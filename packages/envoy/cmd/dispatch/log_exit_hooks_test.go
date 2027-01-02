//go:build testhooks

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	heldLinesMarkEvery = 100 * time.Millisecond
	heldLinesGrace     = 6 * time.Second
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

// lateExit is how long after the drain's deadline, or after the ordered stop where that ends later
// or standard error is read, a loaded machine may take to end the process.
// The write counted from the end of the ordered stop ends another half second later.
const lateExit = 1500 * time.Millisecond

// TestASignalledStopExitsByItsBudgetWithStandardErrorHeld measures the stop and its cleanup,
// all but the emptying of the diagnostic and stop-report queues, before the final Log drain, with
// standard error blocked from the first mark and legacy diagnostics writable.
// A role route settled before the signal leaves its line in the Log's queue. Nothing reads the
// queue where standard error stays held, so the second row, the same up to the end of Dispatch's
// own stop, takes standard error only then: what it reads had waited in the queue through the stop,
// but for the first mark, which the Log's writer had taken out and was blocked on.
// The first row needs its long hold: after a short one, a write counted from the end of the ordered
// stop would end within lateExit of the drain's deadline. The second row has the runtime's grace: a
// stop that ends after the drain's deadline leaves the queue unwritten, and on a slow machine a stop
// can end later than heldLinesGrace allows.
//
//nolint:paralleltest // it holds a step to a wall-clock bound load could break: the ordered stop may go on after the rename's answer only as long as the time from heldStopTakes to the drain's deadline, half a second before heldLinesGrace.
func TestASignalledStopExitsByItsBudgetWithStandardErrorHeld(t *testing.T) {
	const (
		drained        = heldLinesGrace - 500*time.Millisecond
		stopAfterWrite = drained - heldStopTakes
	)
	for _, row := range []struct {
		name    string
		command cmdtest.Command
		held    time.Duration
		taken   bool
	}{
		{name: "to the exit", command: heldLinesCommand(), held: heldStopTakes},
		{name: "until its own stop has ended", command: failedServeLinesCommand(), held: 500 * time.Millisecond, taken: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, natsURL := multiprocessNATS(t)
			envoybustest.ProvisionURL(t, natsURL, 1)
			database := storetest.Open(t)
			p, stderr := startDispatchWithHeldStandardError(t, databaseURLOf(t, database), natsURL, row.command)
			p.waitHealthy(t)
			eventID := settleRoleRoute(t, p, database)
			_, answered, release := holdRename(t, p, database)
			signalled := p.Terminate(t)
			testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(signalled.Add(row.held)),
				"the ordered stop waits for the rename, which only the release of the lock below ends")
			release()
			var written <-chan standardError
			if row.taken {
				p.awaitLoggedLine(t, logLine(stopEndedLine))
				written = takeStandardError(stderr)
			}
			testwait.Receive(t, "Dispatch to exit after SIGTERM", p.Exited)
			exited := time.Since(signalled)
			stopped := p.loggedLineAt(t, logLine(stopEndedLine)).Sub(signalled)
			renamed := testwait.Receive(t, "the rename's answer", answered)
			if renamed.err != nil || renamed.status != http.StatusOK {
				t.Fatalf("the rename the ordered stop waited for answered %d (%v), want 200:\n%s", renamed.status, renamed.err, p.Output.String())
			}
			wrote := renamed.at.Sub(signalled)
			t.Logf("the rename was answered %s after SIGTERM; Dispatch's ordered stop and deferred cleanup ended after %s; Dispatch exited after %s", wrote, stopped, exited)
			if stopped < row.held {
				t.Fatalf("Dispatch's whole stop ended %s after SIGTERM, before the rename's hold of %s:\n%s",
					stopped, row.held, p.Output.String())
			}
			if stopped-wrote > stopAfterWrite {
				t.Fatalf("Dispatch's stop went on for %s after the rename it waited for, want at most %s:\n%s",
					stopped-wrote, stopAfterWrite, p.Output.String())
			}
			if code := p.Cmd.ProcessState.ExitCode(); code != 0 {
				t.Fatalf("Dispatch exited %d after SIGTERM, want 0 from its ordered stop:\n%s", code, p.Output.String())
			}
			if row.taken {
				if late := exited - stopped; late >= lateExit {
					t.Errorf("Dispatch exited %s after its own stop had ended, want under %s: standard error took its Log's queue then:\n%s",
						late, lateExit, p.Output.String())
				}
				requireLinesQueuedAt(t, testwait.Receive(t, "the end of Dispatch's standard error", written), eventID, signalled)
				return
			}
			if exited < drained {
				t.Fatalf("Dispatch exited %s after SIGTERM, before the last half second of its grace of %s: its Log's drain did not wait on held standard error:\n%s",
					exited, heldLinesGrace, p.Output.String())
			}
			if end := max(drained, stopped); exited >= end+lateExit {
				t.Fatalf("Dispatch exited %s after SIGTERM, want at most %s after %s, the later of its stop's end and the start of the last half second of its grace of %s: its Log's drain ran past that:\n%s",
					exited, lateExit, end, heldLinesGrace, p.Output.String())
			}
			requireStandardErrorStayedHeld(t, stderr)
		})
	}
}

func settleRoleRoute(t *testing.T, p *dispatchProcess, database *store.Store) string {
	t.Helper()
	p.createProject(t, "QUEUED", "Queued lines")
	key, _ := p.createIssueIn(t, "QUEUED", "Routed to "+unclaimedRole, "The issue a role route leaves from.")
	if _, err := database.Pool.Exec(context.Background(), `update issues set route = $2 where key = $1`, key, "role:"+unclaimedRole); err != nil {
		t.Fatalf("route %s to role:%s: %v", key, unclaimedRole, err)
	}
	rig := &eventLinesRig{process: p, database: database}
	_, eventID := rig.comment(t, key, "For the queued line.")
	rig.awaitEvent(t, eventID, "published", "published_at is not null")
	return eventID
}

type standardError struct {
	written []byte
	err     error
}

func takeStandardError(read *os.File) <-chan standardError {
	taken := make(chan standardError, 1)
	go func() {
		written, err := io.ReadAll(read)
		taken <- standardError{written, err}
	}()
	return taken
}

func requireLinesQueuedAt(t *testing.T, stderr standardError, eventID string, signalled time.Time) {
	t.Helper()
	if stderr.err != nil {
		t.Fatalf("read Dispatch's standard-error pipe once its stop had ended: %v", stderr.err)
	}
	output := string(bytes.TrimLeft(stderr.written, "\x00"))
	sends, marks := 0, 0
	for _, line := range eventLinesOf(output) {
		at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line.fields["time"]))
		if err != nil {
			t.Fatalf("read the time of the line %s: %v", line.raw, err)
		}
		if !at.Before(signalled) {
			continue
		}
		switch {
		case line.fields["event"] == "envoy.role_send" && line.fields["event_id"] == eventID:
			sends++
		case line.fields["event"] == "envoy.mark" && number(line.fields["line"]) > 1:
			marks++
		}
	}
	if sends != 1 || marks == 0 {
		t.Errorf("Dispatch's queue held %d role-send lines of event %s and %d marks after the first from before SIGTERM, want one line and at least one mark:\n%s",
			sends, eventID, marks, output)
	}
}

const failedStopWrite = 5 * time.Second

// lateFailedExit is how long after the end its stop's causes set, or after the stop where that ends
// later, a loaded machine may take to end the process. Each row's times put every other end at least
// a second later than that for a stop that ends by the end its causes set. A write counted from the
// end of the stop ends later than that for every stop.
const lateFailedExit = 2 * time.Second

const stopAfterRename = 3 * time.Second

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
			p, stderr := startDispatchWithHeldStandardError(t, databaseURLOf(t, database), "", row.command)
			p.waitHealthy(t)
			_, answered, release := holdRename(t, p, database)
			if err := p.Cmd.Process.Signal(syscall.SIGUSR2); err != nil {
				t.Fatalf("send Dispatch SIGUSR2: %v", err)
			}
			failureLine := logLine("dispatch: serve")
			p.awaitLoggedLine(t, failureLine)
			failed := p.loggedLineAt(t, failureLine)
			const stopping = "the ordered stop the Serve failure began waits for the rename, which only the release of the lock below ends"
			if row.heldStop {
				p.awaitLoggedLine(t, logLine(stopHeldLine))
			} else {
				p.awaitLoggedLine(t, logLine("dispatch: shutting down"))
				testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(failed.Add(row.signalled)), stopping)
			}
			signalled := p.Terminate(t)
			testwait.Quiet(t, "Dispatch's exit", p.Exited, time.Until(failed.Add(row.stopTakes)), stopping)
			release()
			testwait.Receive(t, "Dispatch to exit after its Serve failure and SIGTERM with standard error held", p.Exited)
			exited := time.Now()
			out := p.Output.String()
			renamed := testwait.Receive(t, "the rename's answer", answered)
			if renamed.err != nil || renamed.status != http.StatusOK {
				t.Fatalf("the rename the ordered stop waited for answered %d (%v), want 200:\n%s", renamed.status, renamed.err, out)
			}
			if code := p.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Fatalf("Dispatch exited %d, want 1 from the Serve failure its closed socket made:\n%s", code, out)
			}
			opened, closed := receiptLifecycle(out)
			if opened.Instance == "" || opened.Instance != closed.Instance || closed.Sequence <= opened.Sequence {
				t.Errorf("the forced exit lost its receipt close: open %+v, close %+v:\n%s", opened, closed, out)
			}
			if !p.loggedLine(logLine("dispatch: /metrics ends with the server's listener").at("WARNING")) {
				t.Errorf("the closed listener did not report its failed metrics handover:\n%s", out)
			}
			stops := p.linesMatching(failureLine)
			if len(stops) != 2 {
				t.Fatalf("Dispatch logged its Serve failure %d times, want once as it came and once as the stop it began ended:\n%s", len(stops), out)
			}
			stopped := lineTime(t, stops[1])
			t.Logf("after its Serve failure the rename was answered in %s, Dispatch's stop ended in %s and Dispatch exited in %s, %s after SIGTERM",
				renamed.at.Sub(failed), stopped.Sub(failed), exited.Sub(failed), exited.Sub(signalled))
			if late := stopped.Sub(renamed.at); late > stopAfterRename {
				t.Fatalf("Dispatch's stop went on for %s after the rename it waited for, want at most %s:\n%s", late, stopAfterRename, out)
			}
			end := failed.Add(failedStopWrite)
			if kill := signalled.Add(row.grace - 500*time.Millisecond); kill.Before(end) {
				end = kill
			}
			if exited.Before(end) {
				t.Fatalf("Dispatch exited %s after its Serve failure, before the end its stop's causes set, %s after it: its Log's drain did not wait on held standard error:\n%s",
					exited.Sub(failed), end.Sub(failed), out)
			}
			if stopped.After(end) {
				end = stopped
			}
			if !exited.Before(end.Add(lateFailedExit)) {
				t.Fatalf("Dispatch exited %s after its Serve failure, want at most %s after the later of its stop's end and the end its stop's causes set, %s after the failure: its Log's write ran past that:\n%s",
					exited.Sub(failed), lateFailedExit, end.Sub(failed), out)
			}
			requireStandardErrorStayedHeld(t, stderr)
		})
	}
}

const undialledHost = "127.0.0.2"

func startDispatchWithHeldStandardError(t *testing.T, databaseURL, natsURL string, command cmdtest.Command) (*dispatchProcess, *os.File) {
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
		NATSURL:       natsURL,
		SkipProvision: true,
		Binary:        cmdtest.BuildCommand(t, command),
		HeldStderr:    write,
		BindPort:      cmdtest.HoldPort(t).Port,
		Env:           map[string]string{"DISPATCH_LISTEN_HOST": undialledHost},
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
	at     time.Time
}

const renamedWhileTheStopWaits = "Renamed while the stop waits"

func holdRename(t *testing.T, p *dispatchProcess, database *store.Store) (key string, answered <-chan renameAnswer, release func()) {
	t.Helper()
	key, artifactID := p.createIssue(t)
	waitForSettlementOwed(t, database, artifactID, false)
	answered, release = holdRenameOf(t, p, database, key, renamedWhileTheStopWaits)
	return key, answered, release
}

func holdRenameOf(t *testing.T, p *dispatchProcess, database *store.Store, key, title string) (answered <-chan renameAnswer, release func()) {
	t.Helper()
	holder := lockIssue(t, database, key)
	answers := make(chan renameAnswer, 1)
	go func() {
		status, err := p.renameIssue(key, title)
		answers <- renameAnswer{status, err, time.Now()}
	}()
	waitForRenameBehind(t, database, holder)
	return answers, func() {
		if err := holder.Rollback(context.Background()); err != nil {
			t.Fatalf("release the issue lock: %v", err)
		}
	}
}

func waitForRenameBehind(t *testing.T, database *store.Store, holder pgx.Tx) uint32 {
	t.Helper()
	return storetest.WaitForSessionBehind(t, database, holder, storetest.ConnOf(holder).Config().RuntimeParams["application_name"], store.OwnerLockStatement)
}
