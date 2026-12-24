//go:build twobuild && redeliverylong

package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTwoImagesReleaseTheListenerWaitsOutTheEarlierLimitAndTheEarlierSweepStops(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	w.startEarlier(t)
	w.waitSweeps(t, "earlier", 3, time.Time{})
	first := w.github.arm("earlier", false, 90)
	waitFor(t, first.answered, time.Minute, "the earlier image's 429")
	w.startCurrent(t, "this release's Dispatch")
	w.startListener(t)
	w.requireQuiet(t, first.at, first.reset, "the earlier image's 429")
	resumed := w.requireResumed(t, "listener", first.reset, 10*time.Second)
	second := w.github.arm("listener", false, 60)
	waitFor(t, second.answered, time.Minute, "the listener's 429")
	var until time.Time
	testwait.Until(t, "the listener to persist its second refusal", func() (string, bool) {
		kv := w.state.bucket(t)
		if kv == nil {
			return "the redelivery bucket has not opened", false
		}
		hold, _, err := redeliver.CarryHold(t.Context(), *kv, "", redeliver.Hold{})
		if err != nil || hold.StruckAt.Before(second.at) {
			return fmt.Sprintf("hold struck at %s, read error %v", stamp(hold.StruckAt), err), false
		}
		until = hold.Until
		return stamp(until), true
	})
	if until.Before(second.reset) {
		t.Fatalf("second hold ends at %s, before GitHub's 60-second reset %s", stamp(until), stamp(second.reset))
	}
	w.requireQuiet(t, second.at, until, "the listener's persisted hold after its 429")
	w.requireResumed(t, "listener", until, 10*time.Second)
	if after := w.github.within("earlier", first.reset, time.Now()); len(after) > 0 {
		t.Errorf("the earlier image swept beside this release's listener, which resumed at %s:\n%v", stamp(resumed.start), after)
	}
}

func TestTwoImagesRollbackAfterASIGKILLTheEarlierImageStaysStoppedUntilTheHandoff(t *testing.T) {
	t.Parallel()
	w := newTwoImages(t)
	dispatchSlots.reserve(t, 2)
	earlier, current, listening := w.startEarlierThenCurrent(t)
	waitForEarlierSkip(t, earlier)
	if swept := w.github.within("earlier", listening, time.Now()); len(swept) > 0 {
		t.Errorf("the earlier image swept beside this release's Dispatch:\n%v", swept)
	}
	w.waitForRenewedGate(t, current)
	inFlight := w.github.arm("listener", true, 600)
	waitFor(t, inFlight.arrived, time.Minute, "a listener request in flight")
	skipsBeforeKill := strings.Count(earlier.Output.String(), twoImagesEarlierFencedPasses)
	killed, gate := w.killDispatch(t, current)
	t.Logf("this release's Dispatch killed at %s with a listener request in flight; the gate it left ends %s", stamp(killed), stamp(gate.Until))
	close(inFlight.release)
	waitFor(t, inFlight.answered, time.Minute, "the 429 of the request in flight")
	stoppedUntil := gate.Until.Add(60 * time.Second)
	if swept := w.github.waitForSweeps(t, "earlier", killed, stoppedUntil, 1); len(swept) > 0 {
		t.Fatalf("the earlier image swept after the kill and before the handoff:\n%v", swept)
	}
	skips := strings.Count(earlier.Output.String(), twoImagesEarlierFencedPasses)
	if skips <= skipsBeforeKill {
		t.Errorf("the earlier image logged no pass of its sweep skipped as served: it took no free lease, so this row shows nothing of the fence")
	}
	out := w.handoff(t)
	if !strings.Contains(out, twoImagesHandoffHandedBack) {
		t.Fatalf("the handoff did not hand back:\n%s", out)
	}
	w.requireQuiet(t, inFlight.at, inFlight.reset, "the 429 the listener met after the kill")
	w.requireResumed(t, "earlier", inFlight.reset, 10*time.Second)
	if after := w.github.within("listener", inFlight.at, time.Now()); len(after) > 0 {
		t.Errorf("the listener swept after its 429:\n%v", after)
	}
}
