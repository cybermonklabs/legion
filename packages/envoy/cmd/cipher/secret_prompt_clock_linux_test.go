//go:build linux && (amd64 || arm64)

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"golang.org/x/sys/unix"
)

func usePromptClock(t *testing.T) *clocktest.Fake {
	t.Helper()
	fake := clocktest.New(time.Now())
	restore := promptClock
	promptClock = fake
	t.Cleanup(func() { promptClock = restore })
	return fake
}

const (
	deadlineEntryHead = "fakehead-"
	deadlineEntryRest = "FAKETAIL"
)

const (
	stepHeadRead  = "the read of the entry's head"
	stepNotice    = "the notice that the deadline passed with the entry under way"
	stepReadOn    = "the next read after the notice"
	stepRestRead  = "the read of the entry's rest"
	stepAnswer    = "the answer"
	stepDrainHeld = "the drain's read after the one that answered the deadline's byte"
)

type deadlineStep struct {
	kind   string
	reason error
	at     time.Time
	answer promptRead
}

func (s deadlineStep) String() string {
	switch s.kind {
	case stepNotice:
		return fmt.Sprintf("%s (%v, at %s)", s.kind, s.reason, s.at.Format(time.RFC3339Nano))
	case stepAnswer:
		return fmt.Sprintf("%s (%q, %v)", s.kind, s.answer.line, s.answer.err)
	}
	return s.kind
}

func startDeadlineEntry(t *testing.T, deadline time.Time, atHead func()) (controller *os.File, terminal int, steps <-chan deadlineStep) {
	t.Helper()
	controller, tty := openPTY(t)
	terminal, err := rawFd(tty)
	if err != nil {
		t.Fatal(err)
	}
	read, ended := stopReaderFirst(t)
	out := make(chan deadlineStep, 16)
	report := func(step deadlineStep) {
		select {
		case out <- step:
		default:
		}
	}
	head, noticed, readingOn, restRead := 0, false, false, false
	var rest []byte
	readTerminal = func(fd, wake int, buf []byte, timeout int) (int, error) {
		if noticed && !readingOn {
			readingOn = true
			report(deadlineStep{kind: stepReadOn})
		}
		n, err := read(fd, wake, buf, timeout)
		switch {
		case n <= 0:
		case !readingOn:
			if head < len(deadlineEntryHead) && head+n >= len(deadlineEntryHead) {
				if atHead != nil {
					atHead()
				}
				report(deadlineStep{kind: stepHeadRead})
			}
			head += n
		case !restRead:
			rest = append(rest, buf[:n]...)
			if bytes.Contains(rest, []byte(deadlineEntryRest)) {
				restRead = true
				report(deadlineStep{kind: stepRestRead})
			}
		}
		return n, err
	}
	go func() {
		defer close(ended)
		line, err := readHidden(terminal, deadline, nil, func(reason error) {
			noticed = true
			report(deadlineStep{kind: stepNotice, reason: reason, at: promptClock.Now()})
		})
		report(deadlineStep{kind: stepAnswer, answer: promptRead{line, err}})
	}()
	awaitEchoOff(t, terminal)
	return controller, terminal, out
}

func nextStep(t *testing.T, steps <-chan deadlineStep, kind string) deadlineStep {
	t.Helper()
	step := testwait.Receive(t, "the prompt's "+kind, steps)
	if step.kind != kind {
		t.Fatalf("the prompt's next step was %v; want %s", step, kind)
	}
	return step
}

func requireTheEntryReadToItsEnd(t *testing.T, steps <-chan deadlineStep, controller *os.File, deadline time.Time) {
	t.Helper()
	notice := nextStep(t, steps, stepNotice)
	if notice.at.Before(deadline) {
		t.Fatalf("the prompt refused the entry with its clock at %s, before its value deadline, %s", notice.at.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano))
	}
	var reason valueDeadlineNotice
	if !errors.Is(notice.reason, errValueTimedOut) || !errors.As(notice.reason, &reason) || reason.interrupt != 0 || reason.inPaste {
		t.Fatalf("the prompt refused the entry for %#v; want a valueDeadlineNotice naming no interrupt key and no open paste, on a terminal that is not the controlling one", notice.reason)
	}
	nextStep(t, steps, stepReadOn)
	if _, err := controller.Write([]byte(deadlineEntryRest + "\r")); err != nil {
		t.Fatal(err)
	}
	nextStep(t, steps, stepRestRead)
	if got := nextStep(t, steps, stepAnswer).answer; got.line != nil || !errors.Is(got.err, errValueTimedOut) {
		t.Fatalf("readHidden = %q, %v; want no line and errValueTimedOut", got.line, got.err)
	}
}

func awaitTerminalInput(t *testing.T, terminal, n int, what string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to reach the terminal, %d bytes (the bytes it held unread)", what, n), func() (int, bool) {
		queued, err := unix.IoctlGetInt(terminal, unix.TIOCINQ)
		if err != nil {
			t.Fatalf("read how many bytes the terminal holds unread (TIOCINQ): %v", err)
		}
		return queued, queued >= n
	})
}

// TestAPromptWatchReadsTheDeadlinesByteAsNoSignal: the value deadline's byte on the watcher's pipe
// (deadlinePassed) is no signal. A signal byte beside it, before or after, is the signal the
// watcher's stop answers, whether a death or a stop: the deadline's byte neither ends nor hides it.
// Alone it is no signal at all. The watcher's next answers it as sig 0, which the reader's signal
// takes as the deadline's wake: it answers nil, and records no death, stop or resume.
//
//nolint:paralleltest // it changes the process's signal handling (watchPromptSignals, signal.Notify until the watcher's stop).
func TestAPromptWatchReadsTheDeadlinesByteAsNoSignal(t *testing.T) {
	start := func(t *testing.T) (w *promptWatch, stop func() promptSignal) {
		t.Helper()
		w, _, err := watchPromptSignals(func() error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		stop = sync.OnceValue(w.stop)
		t.Cleanup(func() { stop() })
		return w, stop
	}
	for _, row := range []struct {
		name  string
		bytes []syscall.Signal
		want  syscall.Signal
	}{
		{"a termination then the deadline", []syscall.Signal{syscall.SIGTERM, 0}, syscall.SIGTERM},
		{"the deadline then a termination", []syscall.Signal{0, syscall.SIGTERM}, syscall.SIGTERM},
		{"a stop then the deadline", []syscall.Signal{syscall.SIGTSTP, 0}, syscall.SIGTSTP},
		{"the deadline then a stop", []syscall.Signal{0, syscall.SIGTSTP}, syscall.SIGTSTP},
		{"the deadline alone", []syscall.Signal{0}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, stop := start(t)
			for _, sig := range row.bytes {
				if sig == 0 {
					w.deadlinePassed()
					continue
				}
				if _, err := w.notify.Write([]byte{byte(sig)}); err != nil {
					t.Fatal(err)
				}
			}
			if got := stop(); got.sig != row.want || got.err != nil {
				t.Fatalf("stop answered %v, %v; want %v and no error", got.sig, got.err, row.want)
			}
		})
	}
	t.Run("the reader takes it as the deadline's wake", func(t *testing.T) {
		w, _ := start(t)
		w.deadlinePassed()
		event, took, err := w.next(0)
		if err != nil || !took || event.sig != 0 || event.err != nil {
			t.Fatalf("next = %+v, %t, %v; want the deadline's byte as sig 0", event, took, err)
		}
		var tty promptTerminal
		if err := tty.signal(event); err != nil || !tty.woke || tty.death != 0 || tty.mayBeBackground || tty.stopped {
			t.Fatalf("signal(%+v) = %v, woke %t, death %v, mayBeBackground %t, stopped %t; want nil, the wake recorded, and no death, stop or resume",
				event, err, tty.woke, tty.death, tty.mayBeBackground, tty.stopped)
		}
	})
}

// TestAValueDeadlineThatPassesWhileTheReaderHandlesInputReadsTheEntryToItsEnd: the deadline passes
// while the reader handles the entry's head, so the loop's own reading of the clock finds it passed
// with the deadline's byte still on the watcher's pipe, and the notice that follows (whenHeld)
// takes that byte. The wake it records ends no read of the entry's rest: the notice comes once,
// the reader reads on to the line's end, and only then answers errValueTimedOut, nothing left
// unread. The deadline is on a fake clock (promptClock), which the wrapper moves to the deadline,
// on the reader's goroutine, as it returns the read of the head.
//
//nolint:paralleltest // it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, watchPromptSignals, signal.Notify; (*promptTerminal).raise, a signal to this process, unix.Kill); it sets a package variable the package's other tests read (promptClock, which usePromptClock swaps for a clocktest fake; readTerminal, which stopReaderFirst and the test's own wrapper set).
func TestAValueDeadlineThatPassesWhileTheReaderHandlesInputReadsTheEntryToItsEnd(t *testing.T) {
	fake := usePromptClock(t)
	deadline := fake.Now().Add(2 * time.Second)
	controller, terminal, steps := startDeadlineEntry(t, deadline, func() { fake.Set(deadline) })
	fake.AwaitArmedAt(t, "the value deadline", deadline)
	if _, err := controller.Write([]byte(deadlineEntryHead)); err != nil {
		t.Fatal(err)
	}
	nextStep(t, steps, stepHeadRead)
	requireTheEntryReadToItsEnd(t, steps, controller, deadline)
	if n := unread(t, terminal); n != 0 {
		t.Fatalf("%d bytes of the entry were left unread, for the shell", n)
	}
}

// TestADeadlineByteOnThePipeWhenTheLineEndsEndsNoDrain: the deadline's timer fires as the line ends,
// so its byte is on the watcher's pipe as the drain of what follows the line begins. The drain
// takes it as an event and reads on through its quiet window: what follows the line is read, and
// refused as more than one line (errMoreThanOneLine), nothing left unread. The deadline is on a
// fake clock (promptClock), which the wrapper moves to the deadline as it returns the read that
// ends the line. The drain's read after the one that answered the byte is held until the terminal
// holds what follows the line (awaitTerminalInput), so its quiet window, on the real clock, starts
// with it there.
//
//nolint:paralleltest // it signals the test process or changes its signal handling (var main.readHidden, main.readHiddenAtTerminal, watchPromptSignals, signal.Notify; (*promptTerminal).raise, a signal to this process, unix.Kill); it sets a package variable the package's other tests read (promptClock, which usePromptClock swaps for a clocktest fake; readTerminal, which stopReaderFirst and the test's own wrapper set).
func TestADeadlineByteOnThePipeWhenTheLineEndsEndsNoDrain(t *testing.T) {
	fake := usePromptClock(t)
	deadline := fake.Now().Add(2 * time.Second)
	controller, tty := openPTY(t)
	terminal, err := rawFd(tty)
	if err != nil {
		t.Fatal(err)
	}
	read, ended := stopReaderFirst(t)
	released := make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	steps := make(chan deadlineStep, 2)
	lineEnded, eventAnswered, held := false, false, false
	readTerminal = func(fd, wake int, buf []byte, timeout int) (int, error) {
		if eventAnswered && !held {
			held = true
			steps <- deadlineStep{kind: stepDrainHeld}
			<-released
		}
		n, err := read(fd, wake, buf, timeout)
		switch {
		case !lineEnded && n > 0 && bytes.ContainsAny(buf[:n], "\r\n"):
			lineEnded = true
			fake.Set(deadline)
		case lineEnded && n == -2:
			eventAnswered = true
		}
		return n, err
	}
	go func() {
		defer close(ended)
		line, err := readHidden(terminal, deadline, nil, nil)
		steps <- deadlineStep{kind: stepAnswer, answer: promptRead{line, err}}
	}()
	awaitEchoOff(t, terminal)
	fake.AwaitArmedAt(t, "the value deadline", deadline)
	if _, err := controller.Write([]byte("typed\r")); err != nil {
		t.Fatal(err)
	}
	nextStep(t, steps, stepDrainHeld)
	if _, err := controller.Write([]byte("more")); err != nil {
		t.Fatal(err)
	}
	awaitTerminalInput(t, terminal, len("more"), "what follows the line")
	release()
	if got := nextStep(t, steps, stepAnswer).answer; got.line != nil || !errors.Is(got.err, errMoreThanOneLine) {
		t.Fatalf("readHidden = %q, %v; want no line and errMoreThanOneLine: the drain reads what follows the line", got.line, got.err)
	}
	if n := unread(t, terminal); n != 0 {
		t.Fatalf("%d bytes of what followed the line were left unread, for the shell", n)
	}
}
