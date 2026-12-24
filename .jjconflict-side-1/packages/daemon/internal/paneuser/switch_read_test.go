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

var firstStart = sync.OnceValue(func() error { return exec.Command("true").Run() })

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

func TestAReadPastItsDeadlineAnswersTheEndOfTheOutput(t *testing.T) {
	t.Parallel()
	answers := endedPipe(t, `{"kind":"done"}`)
	defer answers.Close()
	line, err := readLine(outputOf(answers))
	if string(line) != `{"kind":"done"}` || !errors.Is(err, io.EOF) {
		t.Fatalf("the read past its deadline answered %q, %v; want the last line and the end of the output", line, err)
	}
}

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

const forksBeside = 100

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
