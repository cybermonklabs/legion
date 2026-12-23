package eventline

import (
	"context"
	"sync"
	"time"
)

// exitAfterLines is how much of a runtime's grace a stop keeps after the Log's drain gives up:
// half a second, for the process to exit before the runtime kills it.
const exitAfterLines = 500 * time.Millisecond

// A StopWindow is when a program's stop ends its Log's write of what it holds queued (StopLog).
// The stop's first cause opens it: a stop that no signal of a runtime's kill began (Begin) ends the
// write drainWait after it began, and a signal that a runtime's kill follows (Watch) ends it
// exitAfterLines before that kill. A signal that comes once the window is open brings the end to
// exitAfterLines before its own kill where that comes sooner and never moves it later, so a signal
// during a stop that a failure began cannot give that stop the signal's own window. The zero value
// is a window no cause has opened.
type StopWindow struct {
	mu sync.Mutex
	// by is when the write ends, and timer closes ended then; both are zero until a cause opens
	// the window.
	by    time.Time
	ended chan struct{}
	timer *time.Timer
	// signals is the context Watch watches, and stamped closes once the kill its end answered is
	// in the window; both are nil until Watch.
	signals context.Context
	stamped <-chan struct{}
}

// Begin opens the window drainWait from now, for a stop that no signal of a runtime's kill began:
// a failure, or an exit. A signal that ended the watched context before it is the stop's first
// cause, and its kill is put in by a goroutine of its own (Watch), so Begin first waits for that
// kill to be in the window. A window that a cause opened already keeps its end.
func (w *StopWindow) Begin() {
	w.mu.Lock()
	signals, stamped := w.signals, w.stamped
	w.mu.Unlock()
	if signals != nil && signals.Err() != nil {
		<-stamped
	}
	w.open(time.Now().Add(drainWait), false)
}

// Watch puts the end of signals into the window as it comes. kill answers the runtime's kill after
// a signal that arrived at arrived, which opens the window exitAfterLines before it or brings the
// end there; it answers zero for an end that no runtime's kill follows, such as the stop of the
// program's signal handling, which leaves the window as it is. A window watches one context, so a
// program calls Watch once, before its stop can begin.
func (w *StopWindow) Watch(signals context.Context, kill func(arrived time.Time) time.Time) {
	stamped := make(chan struct{})
	w.mu.Lock()
	w.signals, w.stamped = signals, stamped
	w.mu.Unlock()
	context.AfterFunc(signals, func() {
		defer close(stamped)
		if at := kill(time.Now()); !at.IsZero() {
			w.open(at.Add(-exitAfterLines), true)
		}
	})
}

// open ends the window at by where no cause opened it, and, where earlier is set, where by comes
// before the end it has.
func (w *StopWindow) open(by time.Time, earlier bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		// A timer that has fired has closed ended: the write has ended, and no end comes sooner.
		if !earlier || !by.Before(w.by) || !w.timer.Stop() {
			return
		}
	}
	w.by = by
	ended := w.endedLocked()
	w.timer = time.AfterFunc(time.Until(by), func() { close(ended) })
}

func (w *StopWindow) endedLocked() chan struct{} {
	if w.ended == nil {
		w.ended = make(chan struct{})
	}
	return w.ended
}

// StopLog stops the process's Log as StopBy does, until the window's end: it opens the window as
// Begin does, and a signal that brings the end sooner while it waits ends the wait then.
func (w *StopWindow) StopLog() {
	w.Begin()
	w.mu.Lock()
	ended := w.endedLocked()
	w.mu.Unlock()
	stopUntil(ended)
}
