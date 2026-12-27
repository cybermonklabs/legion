package main

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

type silentCursorReader struct {
	silent int
	cursor bus.StoredKeptRoleCursor
	left   []time.Duration
}

func (r *silentCursorReader) ReadKeptRoleCursorAt(ctx context.Context, _, _ string) (bus.StoredKeptRoleCursor, error) {
	left := time.Duration(math.MaxInt64)
	if deadline, ends := ctx.Deadline(); ends {
		left = time.Until(deadline)
	}
	r.left = append(r.left, left)
	if len(r.left) <= r.silent {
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
	want := bus.StoredKeptRoleCursor{Sequence: 7, Cursor: bus.KeptRoleCursor{Kept: 3}}
	reader := &silentCursorReader{silent: 1, cursor: want}
	walk, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	got, err := readKeptCursorInTries(walk, 7*time.Millisecond, reader, "a-role", bus.KeptRoleCursorSubject("a-role"))
	if err != nil || got != want {
		t.Fatalf("the read-back = %+v, %v, want %+v once the second read is answered", got, err, want)
	}
	if len(reader.left) != 2 {
		t.Errorf("the read-back read %d times, want 2: the unanswered try and the answered one", len(reader.left))
	}
	if walk.Err() != nil {
		t.Errorf("the walk ended with %v, want it to outlast the unanswered try", walk.Err())
	}
}

// The read-back a walk makes gives a try five seconds at most, so a silent leader leaves the walk
// time to ask again.
func TestTheKeptCursorReadBackLeavesTheWalkTimeForAnotherTry(t *testing.T) {
	t.Parallel()
	reader := &silentCursorReader{}
	walk, cancel := context.WithTimeout(context.Background(), 2*time.Hour)
	defer cancel()
	if _, err := readBackKeptCursor(walk, reader, "a-role", bus.KeptRoleCursorSubject("a-role")); err != nil {
		t.Fatalf("the read-back = %v, want its one answered read", err)
	}
	if len(reader.left) != 1 || reader.left[0] > 5*time.Second {
		t.Errorf("the read-back's tries had %v left, want one with at most 5s", reader.left)
	}
}
