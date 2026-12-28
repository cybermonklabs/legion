//go:build linux

package memoryguard

import (
	"strings"
	"testing"
	"time"
)

type panickingReader struct{}

func (panickingReader) Read([]byte) (int, error) { panic("a test's read panics") }

func TestTheWakeReaderEndsItsWatchOnAPanicWithThePanicAsItsError(t *testing.T) {
	modified := make(chan struct{}, 1)
	w := &fileWatch{modified: modified}
	done := make(chan struct{})
	go func() {
		defer close(done)
		readModified(panickingReader{}, modified, w)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the reader did not return after its read panicked")
	}
	select {
	case _, open := <-modified:
		if open {
			t.Fatal("the watch's channel took a value after the reader's panic, want it closed")
		}
	default:
		t.Fatal("the watch's channel is open and empty after the reader returned, want it closed")
	}
	want := "panic: a test's read panics at "
	if w.err == nil || !strings.HasPrefix(w.err.Error(), want) || !strings.Contains(w.err.Error(), "wake_linux_test.go:") {
		t.Fatalf("the watch's err is %v, want one starting %q that names this test's file", w.err, want)
	}
}
