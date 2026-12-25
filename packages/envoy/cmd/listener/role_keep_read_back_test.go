package main

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

// silentCursorReader answers no read of a kept lane's cursor before its silent ones are spent, as a
// stream with no leader answers none, and then the cursor it holds.
type silentCursorReader struct {
	silent int
	reads  int
	cursor bus.StoredKeptRoleCursor
}

func (r *silentCursorReader) ReadKeptRoleCursorAt(ctx context.Context, _, _ string) (bus.StoredKeptRoleCursor, error) {
	r.reads++
	if r.reads <= r.silent {
		<-ctx.Done()
		return bus.StoredKeptRoleCursor{}, ctx.Err()
	}
	return r.cursor, nil
}

// The read-back of a kept lane's cursor after a cursor write whose answer was lost ends a try that
// gets no answer at the try's own limit and reads again while the walk lasts, so a silent leader
// costs the walk one try, not its whole window, and the read is never taken as no cursor.
func TestTheKeptCursorReadBackAsksAgainAfterATryThatGetsNoAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		want := bus.StoredKeptRoleCursor{Sequence: 7, Cursor: bus.KeptRoleCursor{Kept: 3}}
		reader := &silentCursorReader{silent: 1, cursor: want}
		walk, cancel := context.WithTimeout(context.Background(), roleKeepDrainWindow)
		defer cancel()
		began := time.Now()
		got, err := readBackKeptCursor(walk, reader, "a-role", bus.KeptRoleCursorSubject("a-role"))
		took := time.Since(began)
		if err != nil || got != want {
			t.Fatalf("the read-back = %+v, %v after %s, want %+v once the second read is answered", got, err, took, want)
		}
		if reader.reads != 2 {
			t.Errorf("the read-back read %d times, want 2: the unanswered try and the answered one", reader.reads)
		}
		if took != keptCursorReadTry {
			t.Errorf("the read-back took %s, want one try's limit, %s, not the walk's %s", took, keptCursorReadTry, roleKeepDrainWindow)
		}
	})
}
