package textout

import (
	"errors"
	"testing"
)

type failingWriter struct {
	writes int
	first  error
	later  error
}

func (w *failingWriter) Write([]byte) (int, error) {
	w.writes++
	if w.writes == 1 {
		return 0, w.first
	}
	return 0, w.later
}

func TestPrinterStopsAfterFirstError(t *testing.T) {
	first := errors.New("first write failed")
	w := &failingWriter{first: first, later: errors.New("later write failed")}
	p := Printer{W: w}
	p.Printf("first %d\n", 1)
	if !errors.Is(p.Err, first) {
		t.Fatalf("first Printf error = %v, want %v", p.Err, first)
	}
	p.Printf("second %d\n", 2)
	if !errors.Is(p.Err, first) {
		t.Errorf("second Printf error = %v, want first error %v", p.Err, first)
	}
	if w.writes != 1 {
		t.Errorf("writer called %d times, want 1", w.writes)
	}
}
