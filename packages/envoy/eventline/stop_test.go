package eventline_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/eventline"
)

// A stop window ends the Log's write by its stop's first cause: 5 seconds after a stop no signal
// began, half a second before the kill of a signal that began it. A signal after that cause, before
// the write or during it, brings the end to half a second before its own kill where that comes
// sooner, and never moves it later; a stop that begins after a signal keeps the signal's end. An end
// of the watched context that no runtime's kill follows opens nothing, and the write, or a stop that
// begins after it (Begin), waits for the kill of a signal that has ended the watched context to be
// put in, however long that takes, rather than open the window itself.
//
//nolint:paralleltest // eventline.InstallForTest replaces the process's Log.
func TestAStopWindowEndsTheWriteByItsFirstCause(t *testing.T) {
	afterGrace := func(grace time.Duration) func(time.Time) time.Time {
		return func(arrived time.Time) time.Time { return arrived.Add(grace) }
	}
	for _, row := range []struct {
		name string
		kill func(arrived time.Time) time.Time
		run  func(r windowRun)
		want time.Duration
	}{
		{name: "an exit no cause began", kill: afterGrace(30 * time.Second), run: func(r windowRun) {
			r.w.StopLog()
		}, want: 5 * time.Second},
		{name: "a stop no signal began, then a signal whose kill comes later", kill: afterGrace(30 * time.Second), run: func(r windowRun) {
			r.w.Begin()
			r.sleep(time.Second)
			r.signal()
			r.w.StopLog()
		}, want: 5 * time.Second},
		{name: "a stop no signal began, then a signal whose kill comes sooner", kill: afterGrace(2 * time.Second), run: func(r windowRun) {
			r.w.Begin()
			r.sleep(time.Second)
			r.signal()
			r.w.StopLog()
		}, want: 2500 * time.Millisecond},
		{name: "a stop no signal began, then a signal during its write whose kill comes later", kill: afterGrace(30 * time.Second), run: func(r windowRun) {
			r.w.Begin()
			go func() {
				r.sleep(time.Second)
				r.signal()
			}()
			r.w.StopLog()
		}, want: 5 * time.Second},
		{name: "a stop no signal began, then a signal during its write whose kill comes sooner", kill: afterGrace(2 * time.Second), run: func(r windowRun) {
			r.w.Begin()
			go func() {
				r.sleep(time.Second)
				r.signal()
			}()
			r.w.StopLog()
		}, want: 2500 * time.Millisecond},
		{name: "a stop a signal began, then a stop no signal began", kill: afterGrace(30 * time.Second), run: func(r windowRun) {
			r.signal()
			r.sleep(time.Second)
			r.w.Begin()
			r.w.StopLog()
		}, want: 29500 * time.Millisecond},
		{name: "an end of the watched context that no kill follows", kill: func(time.Time) time.Time { return time.Time{} }, run: func(r windowRun) {
			r.signal()
			r.sleep(time.Second)
			r.w.StopLog()
		}, want: 6 * time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			if waited := stopWindowRun(t, row.kill, row.run); waited != row.want {
				t.Errorf("the write ended %v after the window's first moment; want %v", waited, row.want)
			}
		})
	}
	for _, row := range []struct {
		name string
		stop func(w *eventline.StopWindow)
	}{
		{name: "a signal whose kill is still being put in", stop: func(w *eventline.StopWindow) {
			w.StopLog()
		}},
		{name: "a signal whose kill is still being put in, then a stop no signal began", stop: func(w *eventline.StopWindow) {
			w.Begin()
			w.StopLog()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var answered chan struct{}
			held := func(arrived time.Time) time.Time {
				<-answered
				return arrived.Add(30 * time.Second)
			}
			waited := stopWindowRun(t, held, func(r windowRun) {
				answered = make(chan struct{})
				r.signal()
				go func() {
					r.sleep(time.Second)
					close(answered)
				}()
				row.stop(r.w)
			})
			if want := 29500 * time.Millisecond; waited != want {
				t.Errorf("the write ended %v after a signal whose kill took a second to put in; want %v", waited, want)
			}
		})
	}
}

// windowRun is what a row's run takes in stopWindowRun's bubble: the window, the signal that ends
// the context the window watches, and the bubble's sleep.
type windowRun struct {
	w      *eventline.StopWindow
	signal func()
	sleep  func(time.Duration)
}

// stopWindowRun runs run in a synctest bubble beside a Log whose output takes nothing, with a line
// queued behind it, and a window that watches the context run's signal ends with a signal's cause
// for the kill that kill answers. It answers how long run took.
func stopWindowRun(t *testing.T, kill func(arrived time.Time) time.Time, run func(r windowRun)) time.Duration {
	t.Helper()
	var waited time.Duration
	synctest.Test(t, func(t *testing.T) {
		output := &heldOutput{}
		log, restore := eventline.InstallForTest(eventline.Dispatch, "replica-a", output, eventline.MarkEvery(time.Hour))
		defer restore()
		log.Flush()
		waiting, release := output.hold()
		defer release()
		eventline.NewSessionStart("ses_held").Write()
		<-waiting
		signals, end := context.WithCancelCause(context.Background())
		defer end(nil)
		var w eventline.StopWindow
		w.Watch(signals, kill)
		began := time.Now()
		run(windowRun{w: &w, signal: func() { end(errors.New("terminated signal received")) }, sleep: time.Sleep})
		waited = time.Since(began)
	})
	return waited
}
