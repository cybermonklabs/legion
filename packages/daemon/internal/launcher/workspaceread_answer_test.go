package launcher

import (
	"bytes"
	"testing"
)

// The launcher keeps no more of its read's output than an answer holds and one byte more, however
// much the read's process writes: a program jj runs there writes into the read's standard error,
// and the launcher is the pod's PID 1. The buffer counts what it was given, so an answer past the
// limit is refused by its whole size. The control is a write within the limit, which is kept whole.
func TestTheReadsOutputIsKeptOnlyUpToTheAnswersLimit(t *testing.T) {
	t.Parallel()
	const limit = 16
	kept := newAnswerBuffer(limit)
	chunk := bytes.Repeat([]byte("x"), 10)
	for range 1000 {
		if n, err := kept.Write(chunk); n != len(chunk) || err != nil {
			t.Fatalf("a write past the limit answered %d, %v; want the whole chunk taken, so the writer sees no error", n, err)
		}
	}
	if got := kept.buf.Len(); got != limit+1 {
		t.Fatalf("after 10000 bytes the buffer holds %d, want the limit and one byte more, %d", got, limit+1)
	}
	if !kept.over() || kept.written != 10000 {
		t.Fatalf("the buffer reads over %t after %d bytes, want over after 10000", kept.over(), kept.written)
	}
	within := newAnswerBuffer(limit)
	_, _ = within.Write([]byte("0123456789abcdef"))
	if within.over() || within.buf.String() != "0123456789abcdef" {
		t.Fatalf("control: a write of the limit is kept as %q, over %t; want it whole and not over", within.buf.String(), within.over())
	}
}
