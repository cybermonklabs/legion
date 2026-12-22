package claudebridge

import (
	"bufio"
	"context"
	"fmt"
	"log"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// longSpan is the span these tests give programbound beside a deadline an hour away: longer than
// that hour, so the deadline less the margin comes first and is what each bound read here takes.
const longSpan = 2 * time.Hour

// Each stop bound of the bridge is registered: under a deadline, a wait takes what is left of it
// less the margin.
//
//nolint:paralleltest // it changes programbound's process-wide deadline.
func TestBridgeStopBoundsUseTheProgramDeadline(t *testing.T) {
	end := time.Now().Add(time.Hour)
	programbound.SetDeadline(end, longSpan)
	t.Cleanup(func() { programbound.SetDeadline(time.Time{}, 0) })
	for _, term := range []struct {
		name  string
		bound *time.Duration
	}{
		{"grace", &graceBound},
		{"drain", &drainTimeoutBound},
		{"inbox flush", &inboxFlushTimeoutBound},
		{"shim flush", &flushTimeoutBound},
		{"exit", &exitTimeoutBound},
		{"held close", &heldCloseTimeoutBound},
	} {
		t.Run(term.name, func(t *testing.T) {
			most := time.Until(end) - programbound.Margin
			got := programbound.Of(term.bound)
			least := time.Until(end) - programbound.Margin
			if got < least || got > most {
				t.Errorf("the stop bound is %s, want the deadline's remaining share between %s and %s", got, least, most)
			}
		})
	}
}

// The input-ending grace and the later SIGTERM grace take their bounds separately. Moving the
// bridge's clock must kill and reap the real child even when the earlier wait had a longer bound.
//
//nolint:paralleltest // it changes programbound's process-wide deadline.
func TestBridgeKillGraceUsesTheDeadlineWhenArmed(t *testing.T) {
	programbound.SetDeadline(time.Now().Add(time.Hour), longSpan)
	t.Cleanup(func() { programbound.SetDeadline(time.Time{}, 0) })

	child, exited := startBridgeGraceChild(t)

	clock := clocktest.New(time.Unix(0, 0))
	logged := &lockedBuffer{}
	b := &bridge{cfg: Config{Clock: clock}, log: log.New(logged, "", 0)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	inputEnded, ended := make(chan struct{}), make(chan struct{})
	go func() {
		b.end(ctx, child.Process, inputEnded, exited, nil)
		close(ended)
	}()
	close(inputEnded)
	inputAt := clock.AwaitArmed(t, "the input-ending grace", 1)[0]
	inputGrace := inputAt.Sub(clock.Now())

	// Resetting the deadline leaves the already armed input wait intact, but the kill wait
	// that starts afterward must take the product grace rather than that earlier hour.
	programbound.SetDeadline(time.Time{}, 0)
	clock.Set(inputAt)
	killAt := clock.AwaitArmed(t, "the SIGTERM-to-kill grace", 1)[0]
	if got := killAt.Sub(inputAt); got != Grace {
		t.Fatalf("the later kill wait is %s, want %s after clearing the deadline; the input wait was %s", got, Grace, inputGrace)
	}
	clock.Advance(Grace)
	testwait.Receive(t, "the bridge's end to return", ended)
	testwait.Receive(t, "the killed child to be reaped", exited)
	if got := exitStatus(child.ProcessState); got != 128+int(syscall.SIGKILL) {
		t.Errorf("the child exited with status %d, want SIGKILL's %d", got, 128+int(syscall.SIGKILL))
	}
	for _, want := range []string{
		fmt.Sprintf("Claude Code is still running %v after its input ended: sending SIGTERM", inputGrace),
		fmt.Sprintf("Claude Code is still running %v after SIGTERM; killing it", Grace),
	} {
		if !strings.Contains(logged.String(), want) {
			t.Errorf("the bridge did not log its wait's own grace %q:\n%s", want, logged)
		}
	}
}

// The input-ending wait takes its deadline when armed, even after stopping has armed the kill wait.
//
//nolint:paralleltest // it changes programbound's process-wide deadline.
func TestBridgeInputGraceUsesTheDeadlineWhenArmed(t *testing.T) {
	programbound.SetDeadline(time.Time{}, 0)
	t.Cleanup(func() { programbound.SetDeadline(time.Time{}, 0) })
	child, exited := startBridgeGraceChild(t)
	clock := clocktest.New(time.Unix(0, 0))
	logged := &lockedBuffer{}
	b := &bridge{cfg: Config{Clock: clock}, log: log.New(logged, "", 0)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	inputEnded, ended := make(chan struct{}), make(chan struct{})
	go func() {
		b.end(ctx, child.Process, inputEnded, exited, nil)
		close(ended)
	}()
	cancel()
	killAt := clock.AwaitArmed(t, "the SIGTERM-to-kill grace before input ends", 1)[0]
	killGrace := killAt.Sub(clock.Now())
	if killGrace != Grace {
		t.Fatalf("the initial kill wait is %s, want the product's %s with no deadline", killGrace, Grace)
	}

	// The kill timer proves end has entered with no deadline. The later input timer must
	// take the newly set deadline, not the product grace that end saw on entry.
	deadline := time.Now().Add(time.Hour)
	programbound.SetDeadline(deadline, longSpan)
	most := time.Until(deadline) - programbound.Margin
	close(inputEnded)
	armed := clock.AwaitArmed(t, "the input-ending grace beside the earlier kill wait", 2)
	least := time.Until(deadline) - programbound.Margin
	inputGrace := armed[1].Sub(clock.Now())
	if inputGrace < least || inputGrace > most {
		t.Fatalf("the later input wait is %s, want the deadline's remaining share between %s and %s; the kill wait captured %s",
			inputGrace, least, most, killGrace)
	}
	if armed[0] != killAt {
		t.Fatalf("the kill wait moved from %s to %s when input ended; its captured grace was %s", killAt, armed[0], killGrace)
	}
	clock.Set(killAt)
	testwait.Receive(t, "the bridge's end to return after its original kill grace", ended)
	testwait.Receive(t, "the child killed after the original kill grace to be reaped", exited)
	if got := exitStatus(child.ProcessState); got != 128+int(syscall.SIGKILL) {
		t.Errorf("the child exited with status %d, want SIGKILL's %d", got, 128+int(syscall.SIGKILL))
	}
	if want := fmt.Sprintf("Claude Code is still running %v after SIGTERM; killing it", killGrace); !strings.Contains(logged.String(), want) {
		t.Errorf("the bridge did not log its kill wait's own grace %q after input armed with %s:\n%s", want, inputGrace, logged)
	}
}

// startBridgeGraceChild starts a real child that ignores SIGTERM, ready before either grace fires.
func startBridgeGraceChild(t *testing.T) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	child := exec.Command("/bin/sh", "-c", "trap '' TERM\nprintf 'ready\\n'\nexec sleep 86400\n")
	stdout, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = child.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = child.Process.Kill()
		testwait.Receive(t, "the grace-test child to be killed and reaped during cleanup", exited)
	})
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		scanner.Scan()
		ready <- scanner.Text()
	}()
	if got := testwait.Receive(t, "the child to ignore SIGTERM", ready); got != "ready" {
		t.Fatalf("the child wrote %q, want ready after ignoring SIGTERM", got)
	}
	return child, exited
}
