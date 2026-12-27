package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
)

type silentCursorReader struct {
	clk    *clocktest.Fake
	silent int
	reads  int
	cursor bus.StoredKeptRoleCursor
}

func (r *silentCursorReader) ReadKeptRoleCursorAt(ctx context.Context, _, _ string) (bus.StoredKeptRoleCursor, error) {
	r.reads++
	if r.reads <= r.silent {
		r.clk.Advance(keptCursorReadTry)
		if ctx.Err() == nil {
			return bus.StoredKeptRoleCursor{}, errors.New("the read outlasts one try's limit")
		}
		return bus.StoredKeptRoleCursor{}, ctx.Err()
	}
	return r.cursor, nil
}

// The read-back of a kept lane's cursor after a cursor write whose answer was lost ends a try that
// gets no answer at the try's own limit and reads again while the walk lasts, so a silent leader
// costs the walk one try, not its whole window, and the read is never taken as no cursor.
func TestTheKeptCursorReadBackAsksAgainAfterATryThatGetsNoAnswer(t *testing.T) {
	t.Parallel()
	clk := clocktest.New(time.Now())
	want := bus.StoredKeptRoleCursor{Sequence: 7, Cursor: bus.KeptRoleCursor{Kept: 3}}
	reader := &silentCursorReader{clk: clk, silent: 1, cursor: want}
	walk, cancel := clock.WithShownTimeout(clk, context.Background(), roleKeepDrainWindow)
	defer cancel()
	got, err := readBackKeptCursor(walk, clk, reader, "a-role", bus.KeptRoleCursorSubject("a-role"))
	if err != nil || got != want {
		t.Fatalf("the read-back = %+v, %v, want %+v once the second read is answered", got, err, want)
	}
	if reader.reads != 2 {
		t.Errorf("the read-back read %d times, want 2: the unanswered try and the answered one", reader.reads)
	}
	if walk.Err() != nil {
		t.Errorf("the walk ended with %v, want one try's limit, %s, spent of its %s", walk.Err(), keptCursorReadTry, roleKeepDrainWindow)
	}
}
