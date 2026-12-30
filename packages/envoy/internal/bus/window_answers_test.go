package bus

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func requireAnswer(t *testing.T, what string, slot *answerSlot, want error) {
	t.Helper()
	select {
	case got := <-slot.answer:
		if got != want {
			t.Fatalf("%s answers %v, want %v", what, got, want)
		}
	default:
		t.Fatalf("%s has no answer, want %v", what, want)
	}
}

func TestAWindowAnswerTakesOnlyWhatCameBeforeItsStop(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a single publish answered before the stop takes its answer", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var book answerBook
				publish := book.slot()
				publish.give(time.Now(), nil)
				book.stop()
				requireAnswer(t, "the publish answered before the stop", publish, nil)
			})
		}},
		{"a single publish whose timeout fires after the stop answers that the window stopped", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var book answerBook
				publish := book.slot()
				go func() {
					time.Sleep(publishAcknowledgementTimeout)
					publish.give(time.Time{}, ErrNotAcknowledged)
				}()
				synctest.Wait()
				if len(publish.answer) != 0 {
					t.Fatal("the publish has an answer before its timeout")
				}
				book.stop()
				time.Sleep(publishAcknowledgementTimeout)
				synctest.Wait()
				requireAnswer(t, "the publish whose timeout fired after the stop", publish, ErrWindowStopped)
			})
		}},
		{"a batch's items read as acknowledged before the stop answer nil and the rest that the window stopped", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var book answerBook
				items := book.batchSlots(3)
				ctx, end, _ := book.batch(context.Background())
				go func() {
					defer end()
					<-ctx.Done()
					book.cover(items[1:], time.Now())
					book.endBatch(items, BatchOutcome{Sent: 3, Stored: 3, Err: context.Cause(ctx)})
				}()
				book.cover(items[:1], time.Now())
				book.stop()
				requireAnswer(t, "the item acknowledged before the stop", items[0], nil)
				requireAnswer(t, "an item the close after the stop acknowledged", items[1], ErrWindowStopped)
				requireAnswer(t, "an item the close after the stop acknowledged", items[2], ErrWindowStopped)
			})
		}},
		{"one acknowledgement's items share one answer against a stop that comes while they are given", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				const rounds, covered = 200, 64
				for round := range rounds {
					var book answerBook
					items := book.batchSlots(covered)
					start := make(chan struct{})
					var both sync.WaitGroup
					both.Go(func() {
						<-start
						book.cover(items, time.Now())
					})
					both.Go(func() {
						<-start
						book.stop()
					})
					close(start)
					both.Wait()
					book.endBatch(items, BatchOutcome{Sent: covered, Stored: covered, Err: ErrWindowStopped})
					first := <-items[0].answer
					for i, item := range items[1:] {
						if got := <-item.answer; got != first {
							t.Fatalf("round %d: item 0 of one acknowledgement answers %v and item %d %v, want one answer for every item it covers", round, first, i+1, got)
						}
					}
				}
			})
		}},
		{"a slot asked for after the stop is refused at once", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var book answerBook
				book.stop()
				late := book.slot()
				requireAnswer(t, "the slot asked for after the stop", late, ErrWindowStopped)
				late.give(time.Now(), nil)
				if len(late.answer) != 0 {
					t.Fatal("the slot asked for after the stop took a second answer")
				}
			})
		}},
		{"the stop ends each batch's context and returns once the batch's goroutine has ended", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var book answerBook
				ctx, end, started := book.batch(context.Background())
				if !started {
					t.Fatal("the open book started no batch")
				}
				var ended atomic.Bool
				go func() {
					<-ctx.Done()
					time.Sleep(publishAcknowledgementTimeout)
					ended.Store(true)
					end()
				}()
				book.stop()
				if !ended.Load() {
					t.Fatal("the stop returned before the batch's goroutine ended")
				}
				if cause := context.Cause(ctx); !errors.Is(cause, ErrWindowStopped) {
					t.Fatalf("the batch's context ended for %v, want %v", cause, ErrWindowStopped)
				}
				if _, _, started := book.batch(context.Background()); started {
					t.Fatal("the stopped book started a batch")
				}
			})
		}},
	} {
		t.Run(row.name, row.run)
	}
}

// Each answer keeps the time of the acknowledgement that gave it, and an answer that is no
// acknowledgement, or that the window's stop decided although one was read after it, has none.
func TestAWindowKeepsTheTimeOfEachAcknowledgementItGave(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
	var book answerBook
	single, refused, open := book.slot(), book.slot(), book.slot()
	items := book.batchSlots(4)
	book.cover(items[:1], first)
	book.cover(items[1:3], first.Add(2*time.Second))
	single.give(first.Add(time.Second), nil)
	refused.give(first.Add(time.Second), ErrNotAcknowledged)
	if got := book.acknowledgedAt(open.answer); !got.IsZero() {
		t.Errorf("a send with no answer yet was acknowledged at %v, want no time", got)
	}
	stopped := make(chan struct{})
	go func() { defer close(stopped); book.stop() }()
	<-stopped
	open.give(first.Add(time.Minute), nil)
	book.cover(items[3:], first.Add(time.Minute))
	book.endBatch(items, BatchOutcome{Sent: 4, Stored: 4})
	for _, want := range []struct {
		what string
		slot *answerSlot
		at   time.Time
	}{
		{"the item the first acknowledgement covered", items[0], first},
		{"an item the second acknowledgement covered", items[1], first.Add(2 * time.Second)},
		{"an item the second acknowledgement covered", items[2], first.Add(2 * time.Second)},
		{"the acknowledged single send", single, first.Add(time.Second)},
		{"the send that was not acknowledged", refused, time.Time{}},
		{"the send acknowledged after the stop", open, time.Time{}},
		{"the item acknowledged after the stop", items[3], time.Time{}},
	} {
		if got := book.acknowledgedAt(want.slot.answer); !got.Equal(want.at) {
			t.Errorf("%s has the time %v, want %v", want.what, got, want.at)
		}
	}
}
