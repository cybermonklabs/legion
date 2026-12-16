package paneuser

import (
	"errors"
	"io"
	"os"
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
	answers, helper := pipeHolding(t, `{"kind":"done"}`)
	if err := helper.Close(); err != nil {
		t.Fatal(err)
	}
	line, err := readLine(outputOf(answers))
	if string(line) != `{"kind":"done"}` || !errors.Is(err, io.EOF) {
		t.Fatalf("the read past its deadline answered %q, %v; want the last line and the end of the output", line, err)
	}
}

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
