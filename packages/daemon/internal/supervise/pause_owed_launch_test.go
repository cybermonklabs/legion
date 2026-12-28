package supervise

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type owedLaunches struct {
	mu     sync.Mutex
	pauses []int64
	refuse error
	ended  func()
}

func (o *owedLaunches) deps(d *Deps) { d.PauseLaunchOwed = o.record }

func (o *owedLaunches) record(_ context.Context, _ Claim, pause int64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.refuse != nil {
		if o.ended != nil {
			o.ended()
		}
		return o.refuse
	}
	o.pauses = append(o.pauses, pause)
	return nil
}

func (o *owedLaunches) refuseWith(err error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refuse = err
}

func (o *owedLaunches) want(t *testing.T, pause int64, owed bool) {
	t.Helper()
	o.mu.Lock()
	got := slices.Clone(o.pauses)
	o.mu.Unlock()
	if owed != (len(got) > 0) || slices.ContainsFunc(got, func(p int64) bool { return p != pause }) {
		t.Fatalf("the pauses that recorded a launch owed are %v, want pause %d owing one: %t", got, pause, owed)
	}
}

func TestTheGatesEndOfAWorkersHeldLaunchRecordsTheLaunchItsPauseOwes(t *testing.T) {
	t.Parallel()
	const pause = int64(7)
	t.Run("a worker whose consumed hold let its launch out", func(t *testing.T) {
		t.Parallel()
		owed := &owedLaunches{}
		h, flag := pauseHarness(t, heldClaim("operator"), owed.deps)
		flag.set(pause)
		h.must(ConsumeHold{Claim: h.token, By: AskedByOperator})

		h.advance(0)

		h.wantState(StateQueued)
		h.wantStarts(h.token, 0)
		owed.want(t, pause, true)
	})
	t.Run("control: the controller under an operator's pause", func(t *testing.T) {
		t.Parallel()
		owed := &owedLaunches{}
		controller := Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController, State: StateQueued}
		h, flag := pauseHarness(t, controller, owed.deps)
		flag.setByOperator(pause)
		h.must(RequestSpawn{Claim: h.token})

		h.advance(0)

		h.wantState(StateQueued)
		h.wantStarts(h.token, 0)
		owed.want(t, pause, false)
	})
	t.Run("a pause that ended before the record lets the launch out", func(t *testing.T) {
		t.Parallel()
		owed := &owedLaunches{refuse: fmt.Errorf("pause %d: %w", pause, ErrPauseEnded)}
		h, flag := pauseHarness(t, heldClaim("operator"), owed.deps)
		owed.ended = func() { flag.set(0) }
		flag.set(pause)
		h.must(ConsumeHold{Claim: h.token, By: AskedByOperator})

		h.advance(0)

		h.wantStarts(h.token, 1)
		owed.want(t, pause, false)
	})
}
