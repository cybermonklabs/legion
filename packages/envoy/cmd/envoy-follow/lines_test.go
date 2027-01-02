package main

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestLines_AParentThatDoesNotReadHoldsNothingUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unread, out := io.Pipe()
		l := newLines(out, clock.Real())
		began := time.Now()
		for n := range 3 * linesKept {
			if wrote, err := fmt.Fprintln(l, "line", n); wrote == 0 || err != nil {
				t.Fatalf("the command hears of its line %d: %d, %v", n, wrote, err)
			}
		}
		if took := time.Since(began); took != 0 {
			t.Errorf("the lines held the command up for %v", took)
		}
		l.end()
		if took := time.Since(began); took != lastLinesWithin {
			t.Errorf("the command ended after %v, want %v", took, lastLinesWithin)
		}
		_ = unread.Close()
	})
}

func TestLines_TheEndOvertakesNoLine(t *testing.T) {
	t.Parallel()
	for range 100 {
		l := &lines{queue: make(chan []byte, linesKept), over: make(chan struct{}), written: make(chan struct{})}
		fmt.Fprintln(l, "first")
		fmt.Fprintln(l, "last")
		close(l.over)
		var out strings.Builder
		if l.writesTo(&out); out.String() != "first\nlast\n" {
			t.Fatalf("the parent gets %q, want both lines", out.String())
		}
	}
}

func TestLines_AllComeInTheirOrderBeforeTheEnd(t *testing.T) {
	t.Parallel()
	var out logtest.Buffer
	l := newLines(&out, clock.Real())
	var want strings.Builder
	for n := range linesKept {
		fmt.Fprintln(l, "line", n)
		fmt.Fprintln(&want, "line", n)
	}
	l.end()
	if got := out.String(); got != want.String() {
		t.Errorf("of %d lines came %d bytes, want %d", linesKept, len(got), want.Len())
	}
}
