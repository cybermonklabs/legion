package leakguard

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// The watch over a read (watchProgress), on the fake clock of a synctest bubble: it ends the read
// exactly its bound after the last progress, and not before, whether the progress is a git's output
// or a pack still arriving. Each row's read makes progress every step for five bounds, then stops.
// The step neither divides the bound nor is a multiple of it, so no progress lands on an instant
// the watch checks, and the last one falls between two checks: a watch that waited a whole bound
// after each check, rather than the rest of the bound from the last progress, ends the read late.
func TestTheWatchEndsAReadItsBoundAfterItsLastProgress(t *testing.T) {
	t.Parallel()
	const bound, step = 2 * time.Minute, 70 * time.Second
	for _, row := range []struct {
		name string
		// progress makes the row's progress once, now; arrived is the last time a pack was written.
		progress func(w *watch, arrived *atomic.Int64)
	}{
		{"a git's output", func(w *watch, _ *atomic.Int64) { w.progressed() }},
		{"a pack still arriving", func(_ *watch, arrived *atomic.Int64) { arrived.Store(time.Now().UnixNano()) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var arrived atomic.Int64
				arriving := func() time.Time {
					if at := arrived.Load(); at != 0 {
						return time.Unix(0, at)
					}
					return time.Time{}
				}
				read, stop := watchProgress(context.Background(), bound, arriving)
				defer stop()
				w := watchOf(read)
				began := time.Now()
				var last time.Time
				for time.Since(began) < 5*bound {
					time.Sleep(step)
					if read.Err() != nil {
						t.Fatalf("the watch ended the read by %s after it began, while it made progress every %s", time.Since(began), step)
					}
					row.progress(w, &arrived)
					last = time.Now()
				}
				<-read.Done()
				if quiet := time.Since(last); quiet != bound {
					t.Errorf("the watch ended the read %s after its last progress, want its bound, %s", quiet, bound)
				}
				if got := stalledBy(read); got != bound {
					t.Errorf("the read's end names the bound %s, want %s (cause %v)", got, bound, context.Cause(read))
				}
			})
		})
	}
}

// A record with the rules is the guard's own time, however long: the watch does not end the read
// while one is (watch.busyWith), and the bound starts again when it leaves them.
func TestTheWatchNeverEndsAReadWhileARecordIsWithTheRules(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound = 2 * time.Minute
		read, stop := watchProgress(context.Background(), bound, nil)
		defer stop()
		err := watchOf(read).busyWith(func() error {
			time.Sleep(3 * bound)
			if read.Err() != nil {
				return fmt.Errorf("the watch ended the read while a record was with the rules: %w", context.Cause(read))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		left := time.Now()
		<-read.Done()
		if quiet := time.Since(left); quiet != bound {
			t.Errorf("the watch ended the read %s after the record left the rules, want its bound, %s", quiet, bound)
		}
	})
}

// A read that ends before its bound ends the watch with it (the stop watchProgress answers), and
// its context then names no stall.
func TestTheWatchsStopNamesNoStall(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const bound = 2 * time.Minute
		read, stop := watchProgress(context.Background(), bound, nil)
		time.Sleep(bound / 2)
		stop()
		if cause := context.Cause(read); !errors.Is(cause, context.Canceled) || stalledBy(read) != 0 {
			t.Errorf("the stopped read's cause is %v, want context.Canceled and no stall", cause)
		}
	})
}
