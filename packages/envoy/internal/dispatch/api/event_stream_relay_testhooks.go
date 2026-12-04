//go:build testhooks

package api

import "context"

// ResetForTest moves the relay onto the event log the test reset hook has emptied, once the
// hook's transaction has committed, as its reset check moves it onto a log reset under its cursor
// (resetCursor). It forgets the horizon and the marks the old log proved (resetEventHorizon), so
// the next generation's first cursor is taken under a horizon proven after the reset. Then, in one
// hold of mu, it ends the running generation (endLocked), which cancels it and closes its stream
// with every subscription it holds before ResetForTest returns, and moves the reset epoch
// (resetEpoch). An events subscription open at the reset meets its closed generation and is ended
// (behind); one opening across it finds the epoch moved (feedEvents); and a start whose cursor
// read the reset crossed installs no generation (subscribe). It closes no socket: each stays open,
// and its page subscribes again on the emptied log.
func (r *eventStreamRelay) ResetForTest() {
	r.server.resetEventHorizon()
	r.mu.Lock()
	defer r.mu.Unlock()
	if g := r.generation; g != nil {
		r.endLocked(g)
	}
	r.resetEpoch++
}

// afterStartRead runs the server's afterRelayStartRead seam (serverHooks), when a test set one,
// on the goroutine of the subscription running a generation's start, with its context: once the
// start has read the log and counted itself in startsRead, before it awaits the horizon
// (firstRelayCursor's read). The production build's twin does nothing.
func (r *eventStreamRelay) afterStartRead(ctx context.Context) {
	if hold := r.server.hooks.afterRelayStartRead; hold != nil {
		hold(ctx)
	}
}
