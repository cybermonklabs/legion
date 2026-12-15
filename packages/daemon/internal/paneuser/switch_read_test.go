package paneuser

import (
	"bufio"
	"errors"
	"os"
	"testing"
	"time"
)

// A daemon stalled as a whole for at least a read deadline's delay, right after the helper wrote
// its last line and exited, wakes with that deadline passed and the line still in the pipe. Go's
// poller answers a read past its deadline without reading the pipe, so the row sets the deadline in
// the past, which is the state such a stall leaves, before the read Host makes reaches the pipe.
// The read still takes the line, and nothing written after it.
func TestAReadPastItsDeadlineStillTakesWhatThePipeHolds(t *testing.T) {
	answers, helper, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer answers.Close()
	defer helper.Close()
	if _, err := helper.WriteString(`{"kind":"done"}` + "\n"); err != nil {
		t.Fatal(err)
	}
	if err := answers.SetReadDeadline(time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	read := bufio.NewReaderSize(outputOf(answers), lineRead)

	line, err := readLine(read)
	if string(line) != `{"kind":"done"}` || err != nil {
		t.Fatalf("the read past its deadline answered %q, %v; want the line the pipe held and no error", line, err)
	}
	// What a process the helper started writes after the deadline is not read: it could write
	// for ever.
	if _, err := helper.WriteString("late\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := readLine(read); len(line) != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the next read answered %q, %v; want nothing and the deadline", line, err)
	}
}
