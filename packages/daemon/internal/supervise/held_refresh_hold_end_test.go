package supervise

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A root architect at its launch failure limit that owes a held refresh waits out the hour before its next launch
// while the refresh row is queued, and its claim does not fail. The hold lasts only while that row waits: once the
// refresh is delivered and its row is gone, the next relaunch that spends the launch budget ends the claim as its
// launch failures ran out, as it ends any claim that owes no refresh.
func TestARootArchitectsHeldRefreshHoldEndsOnceTheRefreshRowIsGone(t *testing.T) {
	t.Parallel()
	h := windowHarnessOf(t, rootClaim(), true)
	var queued atomic.Bool
	queued.Store(true)
	h.m.deps.HeldRefreshPending = func(_ context.Context, issue string) (bool, error) {
		return queued.Load() && issue == rootClaim().Issue, nil
	}
	h.launch()
	first := h.clock.Now()
	for launch := 1; launch < failureLimit; launch++ {
		failBeforeReady(h)
		h.wantStarts(h.token, launch+1)
	}
	h.observe(runtime.Gone)
	wantWaitingOutTheHour(h, failureLimit, first.Add(time.Hour))

	h.advance(first.Add(time.Hour).Sub(h.clock.Now()))
	h.wantStarts(h.token, failureLimit+1)
	h.wantState(StateLaunching)
	h.wantNoFailure()

	// The refresh was delivered, so its row is gone and the architect owes no held refresh.
	queued.Store(false)
	h.observe(runtime.Gone)
	h.wantState(StateFailed)
	h.wantStarts(h.token, failureLimit+1)
	if got := h.claim().Failure; !strings.HasPrefix(got, "launch failures ran out") {
		t.Fatalf("once the refresh row is gone the root architect failed with %q, want its launch failures ran out", got)
	}
}
