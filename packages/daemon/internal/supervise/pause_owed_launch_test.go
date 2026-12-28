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
	asked  int
	onAsk  func(asked int)
}

func (o *owedLaunches) deps(d *Deps) { d.PauseStands, d.PauseLaunchOwed = o.stands, o.record }

func (o *owedLaunches) stands(_ context.Context, _ int64) error {
	o.mu.Lock()
	o.asked++
	asked, refuse, onAsk := o.asked, o.refuse, o.onAsk
	o.mu.Unlock()
	if onAsk != nil {
		onAsk(asked)
	}
	return refuse
}

func (o *owedLaunches) record(ctx context.Context, _ Claim, pause int64, write func(context.Context) error) error {
	o.mu.Lock()
	refuse := o.refuse
	o.mu.Unlock()
	if refuse != nil {
		return refuse
	}
	if err := write(ctx); err != nil {
		return err
	}
	o.mu.Lock()
	o.pauses = append(o.pauses, pause)
	o.mu.Unlock()
	return nil
}

func (o *owedLaunches) askedTimes() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.asked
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
	for _, follow := range []struct {
		name string
		by   func(h *harness)
	}{
		{name: "the resume's event reaches the machine", by: func(h *harness) { h.must(ResumePause{Claim: h.token, Pause: pause}) }},
		{name: "its next probe after a refresh cleared the flag", by: func(h *harness) { h.advance(h.deps.Timeouts.Probe) }},
	} {
		t.Run("a pause the store ended while the flag still holds it keeps the launch held until "+follow.name, func(t *testing.T) {
			t.Parallel()
			const spin = 100
			owed := &owedLaunches{refuse: fmt.Errorf("pause %d: %w", pause, ErrPauseEnded)}
			h, flag := pauseHarness(t, heldClaim("operator"), owed.deps)
			owed.onAsk = func(asked int) {
				if asked == spin {
					flag.set(0)
				}
			}
			flag.set(pause)
			h.must(ConsumeHold{Claim: h.token, By: AskedByOperator})
			before := h.generation()

			h.advance(0)

			if asked, after, starts := owed.askedTimes(), h.generation(), h.starts(h.token); asked != 1 || after != before || starts != 0 {
				t.Fatalf("while the flag lagged the store's resume the gate asked the store %d times, raised the claim's generation %d -> %d and started it %d times; want one ask, no raise and no start",
					asked, before, after, starts)
			}
			flag.set(0)
			follow.by(h)
			h.wantStarts(h.token, 1)
			owed.want(t, pause, false)
		})
	}
}
