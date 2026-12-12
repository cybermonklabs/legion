// packages/envoy/cmd/cipher/secret_prompt_clock_linux_test.go
//go:build linux && (amd64 || arm64)

// The value prompt's deadline on a fake clock (promptClock): the timer that wakes the reader at the
// deadline writes one byte, 0, which no signal uses, to the signal watcher's pipe, and each reader
// of that pipe takes it as the deadline's wake and never as a signal. Linux-only, as
// secret_tty_linux_test.go, whose pseudo-terminal these tests open.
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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testwait"
	"golang.org/x/sys/unix"
)

// usePromptClock makes a fake clock, standing at the machine's now until the test moves it, the
// clock of the create's value window and the prompt's value deadline (promptClock) until t ends,
// and answers it. Call it before stopReaderFirst: cleanups run last-registered first, so the reader
// is joined before the clock goes back.
func usePromptClock(t *testing.T) *clocktest.Fake {
	t.Helper()
	fake := clocktest.New(time.Now())
	restore := promptClock
	promptClock = fake
	t.Cleanup(func() { promptClock = restore })
	return fake
}

// The entry a deadline test types: its head before the deadline passes, and its rest, typed with
// the carriage return that ends the line, once the prompt has said the entry is refused.
const (
	deadlineEntryHead = "fakehead-"
	deadlineEntryRest = "FAKETAIL"
)

// The steps of a prompt that reads an entry across its value deadline (deadlineStep.kind).
const (
	stepHeadRead  = "the read of the entry's head"
	stepNotice    = "the notice that the deadline passed with the entry under way"
	stepReadOn    = "the next read after the notice"
	stepRestRead  = "the read of the entry's rest"
	stepAnswer    = "the answer"
	stepDrainHeld = "the drain's read after the one that answered the deadline's byte"
)

// deadlineStep is one step of a prompt under a value deadline, as a test's readTerminal wrapper,
// its onDiscard and the reader's return report it. All three run on the reader's goroutine, so
// the steps come in the reader's order.
type deadlineStep struct {
	kind   string
	reason error      // the notice's reason (stepNotice)
	at     time.Time  // the prompt's clock (promptClock) as the notice came (stepNotice)
	answer promptRead // what the reader returned (stepAnswer)
}

// String is the step as a failure names it: its kind, with the notice's reason and time or the
// answer.
func (s deadlineStep) String() string {
	switch s.kind {
	case stepNotice:
		return fmt.Sprintf("%s (%v, at %s)", s.kind, s.reason, s.at.Format(time.RFC3339Nano))
	case stepAnswer:
		return fmt.Sprintf("%s (%q, %v)", s.kind, s.answer.line, s.answer.err)
	}
	return s.kind
}

// startDeadlineEntry starts readHidden at a fresh terminal with deadline as its value deadline, and
// answers the pseudo-terminal and the reader's steps (deadlineStep) once the reader has turned echo
// off. The notice's step carries the prompt's clock as onDiscard runs. atHead, unless nil, runs on
// the reader's goroutine as the wrapper returns the read that completes deadlineEntryHead, before
// that step is reported. Call it after usePromptClock.
func startDeadlineEntry(t *testing.T, deadline time.Time, atHead func()) (controller *os.File, terminal int, steps <-chan deadlineStep) {
	t.Helper()
	controller, tty := openPTY(t)
	terminal, err := rawFd(tty)
	if err != nil {
		t.Fatal(err)
	}
	read, ended := stopReaderFirst(t)
	out := make(chan deadlineStep, 16)
	// A send never holds the reader: a step past the buffer comes from a prompt the steps
	// before it have already failed.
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

// nextStep waits for the reader's next step, and fails t unless it is kind.
func nextStep(t *testing.T, steps <-chan deadlineStep, kind string) deadlineStep {
	t.Helper()
	step := testwait.Receive(t, "the prompt's "+kind, steps)
	if step.kind != kind {
		t.Fatalf("the prompt's next step was %v; want %s", step, kind)
	}
	return step
}

// requireTheEntryReadToItsEnd follows a prompt whose value deadline has passed with the entry's
// head read: its next step is the notice, at once, given with the prompt's clock (promptClock) at
// or past deadline. The fake reaches the deadline only where the test moves it there, so a notice
// given before that move fails here, however long after it the test looks. The notice names no
// interrupt key, since the pseudo-terminal is not this process's controlling one, and no open
// paste; then the reader reads on, and only then is the entry's rest typed, since the prompt's
// restore discards what the terminal holds unread (ioctlSetTermiosFlush), so a reader that
// answered first could swallow it; the reader reads that rest, and only then answers, with no line
// and errValueTimedOut.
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

// awaitTerminalInput waits until the terminal holds at least n bytes unread (TIOCINQ), what names
// them. A write to the controller has reached the terminal side only once the kernel has moved it
// there, so a test that writes and then lets a held read go on, a read whose quiet window is on
// the real clock, waits here first, or that window races the move. Unlike unread, which sets the
// terminal's mode before it counts, it changes no terminal setting: it is for a terminal the prompt
// holds in its own mode, which turns ICANON off (readHiddenAtTerminal), so TIOCINQ counts every
// byte queued, not only whole lines.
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
		bytes []syscall.Signal // 0 for the deadline's byte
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
				// The byte the watcher writes for a signal it took (run), with no signal sent.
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
	// The deadline's timer writes its byte as the move fires it, and the move waits for that.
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
	// Registered after stopReaderFirst's cleanup, so it runs first: a drain this test holds below
	// goes on to the stop.
	t.Cleanup(release)
	// steps takes the held read and the answer; each is sent once, so the buffer holds both.
	steps := make(chan deadlineStep, 2)
	// The terminal turns the typed carriage return into a line feed.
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
