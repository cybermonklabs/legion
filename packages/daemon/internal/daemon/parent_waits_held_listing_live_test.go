//go:build e2e

package daemon

import (
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func (r *parentWaitsCloseLive) listVerifyingChild(personRoundTrip bool, dispatchURL string) {
	r.t.Helper()
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.Status != "in_progress" || child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 {
		r.t.Fatalf("the listing must be prepared from verifying/testing with retro at 1: %+v", child)
	}
	r.dispatchCaughtUp()
	r.seq = 2
	r.board.retainStatusChange(r.child, 2, "testing", r.key, true)
	if personRoundTrip {
		r.board.retainStatusChange(r.child, 3, "in_progress", r.key, false)
		r.board.retainStatusChange(r.child, 4, "testing", r.key, false)
		r.seq = 4
	}
	r.board.listing()
	r.cfg.DispatchURL = dispatchURL
}

func (r *parentWaitsCloseLive) holdFirstListingRetry() func() {
	clock := clocktest.New(time.Now())
	tune := r.tune
	r.tune = func(o *overrides) {
		tune(o)
		o.refreshClock = clock
	}
	delay := productionRepositoryReads().retry.Initial
	due := clock.Now().Add(delay)
	return func() {
		r.t.Helper()
		clock.AwaitArmedAt(r.t, "the repository refresher to arm its first listing retry", due)
		r.note("the repository refresher armed its first listing retry; advancing its clock by %s", delay)
		clock.Set(due)
	}
}
