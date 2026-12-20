package paneuser

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// pipeHolding is a helper's output pipe that holds what the helper wrote, written, with its read
// deadline passed: the state a daemon stalled as a whole for at least a read deadline's delay,
// right after the helper wrote, wakes to. The helper's end stays open unless the row closes it.
func pipeHolding(t *testing.T, written string) (answers, helper *os.File) {
	t.Helper()
	answers, helper, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = answers.Close()
		_ = helper.Close()
	})
	if _, err := helper.WriteString(written); err != nil {
		t.Fatal(err)
	}
	if err := answers.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	return answers, helper
}

// endedPipe is a pipe like pipeHolding's with the helper's end closed: the output of a helper that
// wrote written and exited. The caller closes it: the forking row makes one per read, and a
// cleanup per pipe would keep every one of them open until the row ends. A clone copies every
// descriptor of this process into its child, which holds them until its exec closes the
// close-on-exec ones or until it exits, so a clone between the pipe's making and the close, which
// this package's rows of Host make beside these rows, would hold the helper's end open past the
// close. A start of a process makes its child under syscall.ForkLock's write side, so the read
// side, held from the pipe's making to the close, keeps that child from getting the end. The one
// clone that takes no lock is the os package's check, at the process's first start, that pidfds
// work (os.checkPidfd), and every start waits for that check to end, so it has ended once
// firstStart has.
//
// The pipe is made here (syscall.Pipe, then the close-on-exec flag), not by os.Pipe: where there
// is no pipe2, as on darwin, os.Pipe takes the read side itself, and a read lock taken twice waits
// behind a fork that asked for the write side between the two, which waits for the first.
func endedPipe(t *testing.T, written string) *os.File {
	t.Helper()
	if err := firstStart(); err != nil {
		t.Fatalf("start a process before the pipe: %v", err)
	}
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	var ends [2]int
	if err := syscall.Pipe(ends[:]); err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(ends[0])
	syscall.CloseOnExec(ends[1])
	// A descriptor that is non-blocking goes to Go's poller (os.NewFile), which deadlines need.
	nonblock := syscall.SetNonblock(ends[0], true)
	answers, helper := os.NewFile(uintptr(ends[0]), "|0"), os.NewFile(uintptr(ends[1]), "|1")
	_, wrote := helper.WriteString(written)
	err := errors.Join(nonblock, wrote, helper.Close())
	if err == nil {
		err = answers.SetReadDeadline(time.Now().Add(-time.Second))
	}
	if err != nil {
		_ = answers.Close()
		t.Fatal(err)
	}
	return answers
}

// firstStart starts a process once (endedPipe).
var firstStart = sync.OnceValue(func() error { return exec.Command("true").Run() })

// Go's poller answers a read past its deadline without reading the pipe, also where the pipe
// holds a line. Host's reader still takes that line, and nothing a process the helper started
// writes after the read found its deadline passed: that could be written for ever.
func TestAReadPastItsDeadlineStillTakesWhatThePipeHolds(t *testing.T) {
	t.Parallel()
	answers, helper := pipeHolding(t, `{"kind":"done"}`+"\n")
	read := outputOf(answers)

	line, err := readLine(read)
	if string(line) != `{"kind":"done"}` || err != nil {
		t.Fatalf("the read past its deadline answered %q, %v; want the line the pipe held and no error", line, err)
	}
	if _, err := helper.WriteString("late\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := readLine(read); len(line) != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the next read answered %q, %v; want nothing and the deadline", line, err)
	}
}

// Past its deadline, the end of the helper's output is still its end: a last line with no newline,
// from a helper that has exited, reaches the answer function as it does where no deadline passed
// (Host).
func TestAReadPastItsDeadlineAnswersTheEndOfTheOutput(t *testing.T) {
	t.Parallel()
	answers := endedPipe(t, `{"kind":"done"}`)
	defer answers.Close()
	line, err := readLine(outputOf(answers))
	if string(line) != `{"kind":"done"}` || !errors.Is(err, io.EOF) {
		t.Fatalf("the read past its deadline answered %q, %v; want the last line and the end of the output", line, err)
	}
}

// The row above, while this process starts other processes, as this package's rows of Host do
// beside it. A fork in the span between the pipe's making and the close of the helper's end held
// that end open past the close, and a read past its deadline then found the pipe empty with a
// writer still there and answered the deadline, not the end of the output (test-arm64 run
// 50161364964). The row reads until forksBeside processes have started beside its reads.
func TestAReadPastItsDeadlineAnswersTheEndOfTheOutputWhileThisProcessForks(t *testing.T) {
	t.Parallel()
	var forks atomic.Int64
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if err := exec.Command("true").Run(); err != nil {
				t.Errorf("start a process beside the reads: %v", err)
				return
			}
			forks.Add(1)
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
	for read := 0; forks.Load() < forksBeside && !t.Failed(); read++ {
		answers := endedPipe(t, `{"kind":"done"}`)
		line, err := readLine(outputOf(answers))
		_ = answers.Close()
		if string(line) != `{"kind":"done"}` || !errors.Is(err, io.EOF) {
			t.Fatalf("read %d, beside %d processes started, answered %q, %v past its deadline; want the last line and the end of the output", read, forks.Load(), line, err)
		}
	}
}

// forksBeside is how many processes the forking row starts beside its reads: several times as
// many as a run without endedPipe's fork lock starts before it fails.
const forksBeside = 100

// A deadline the daemon sets after a read found its deadline passed — the stop's, or the one set
// as the helper exits — cuts none of the reads of what the pipe held then.
func TestADeadlineSetAfterTheCutLeavesWhatThePipeHeldReadable(t *testing.T) {
	t.Parallel()
	answers, _ := pipeHolding(t, `{"kind":"done"}`+"\n")
	output := &heldOutput{pipe: answers}
	part := make([]byte, 4)
	n, err := output.Read(part)
	read := append([]byte(nil), part[:n]...)
	if err := answers.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	for err == nil {
		n, err = output.Read(part)
		read = append(read, part[:n]...)
	}
	if string(read) != `{"kind":"done"}`+"\n" || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the reads took %q and then answered %v; want the line the pipe held, then the deadline", read, err)
	}
}
