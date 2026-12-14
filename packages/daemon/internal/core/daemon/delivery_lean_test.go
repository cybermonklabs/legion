package daemon_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/daemon/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

// The planted faults of the routed comparison, each a subtest of TestDeliveryStepAgreesWithLean.
var plantedRoutedFaults = []routedFault{dropMoot, ownerCheckFirst, carryUnrouted, ordinaryCarryUnrouted, carryTellingOnly}

// The routed step and its Lean copy (Cores/Daemon/Delivery.lean) agree on the whole next state and
// every effect after each event of the fixed routed sequences; each planted fault in the routing
// makes them differ first at the first event where the fault answers otherwise than StepDelivery,
// and the unchanged step passes in the same run.
func TestDeliveryStepAgreesWithLean(t *testing.T) {
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
	runs := fixedRoutedSequences()
	for _, run := range runs {
		if i, diff := firstRoutedDifference(t, run, daemon.StepDelivery); i >= 0 {
			t.Fatalf("seed %d: the routed step and its Lean copy differ first at %s", run.seed, diff)
		}
	}
	for _, f := range plantedRoutedFaults {
		t.Run(string(f), func(t *testing.T) {
			step := faultedStep(f)
			run, want, ok := firstRoutedChange(step)
			if !ok {
				t.Fatal("no fixed routed sequence has an event this fault changes")
			}
			got, diff := firstRoutedDifference(t, run, step)
			if got != want {
				t.Fatalf("seed %d: the faulted step first differs from the copy at event %d, want event %d, the first it changes\n%s",
					run.seed, got, want, diff)
			}
			t.Logf("seed %d: the faulted step first differs from the copy at event %d, the first event it changes", run.seed, got)
		})
	}
}

// The deep run's target: the comparison over the routed sequences that new seeds draw.
func FuzzDeliveryStepAgreesWithLean(f *testing.F) {
	f.Add(uint64(0x6532))
	f.Fuzz(func(t *testing.T, seed uint64) {
		if !leanlink.Available {
			t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
		}
		l, start, evs := routedSequence(seed)
		run := routedRun{seed: seed, limits: l, start: start, events: evs}
		if i, diff := firstRoutedDifference(t, run, daemon.StepDelivery); i >= 0 {
			t.Fatalf("seed %d: the routed step and its Lean copy differ first at %s", seed, diff)
		}
	})
}

// firstRoutedDifference runs the events of run through step and through the Lean copy, both from its
// start, and compares the bytes of the whole next state and of the effects after each event. The
// bytes cannot tell a nil list from an empty one, so a list of the routed answer that is empty and
// not nil counts as a difference too. It answers the index of the first event at which they differ,
// -1 where none does, and both sides there.
func firstRoutedDifference(t *testing.T, run routedRun, step routedStepFunc) (int, string) {
	t.Helper()
	h, err := leancopy.Delivery.Load(leancopy.EncodeDeliveryRun(run.limits, run.start))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	s := run.start
	for i, e := range run.events {
		next, effects := step(run.limits, s, e)
		got, err := h.Step(leancopy.EncodeDeliveryEvent(e))
		if err != nil {
			t.Fatalf("event %d, %+v: %v", i, e, err)
		}
		if list := routedEmptyNotNil(next, effects); list != "" {
			return i, fmt.Sprintf("event %d, %+v: the Go step answered %s as an empty list that is not nil", i, e, list)
		}
		if !bytes.Equal(got, leancopy.EncodeDeliveryStep(next, effects)) {
			leanNext, leanEffects, err := leancopy.DecodeDeliveryStep(got)
			return i, fmt.Sprintf("event %d, %+v:\nGo   %+v\n     %+v\nLean %+v\n     %+v (%v)",
				i, e, next, effects, leanNext, leanEffects, err)
		}
		s = next
	}
	return -1, ""
}

// routedEmptyNotNil names a list of the routed answer that is empty and not nil, "" where none is.
func routedEmptyNotNil(s daemon.DeliveryState, effects []daemon.DeliveryEffect) string {
	switch {
	case s.Tellings != nil && len(s.Tellings) == 0:
		return "the tellings"
	case effects != nil && len(effects) == 0:
		return "the effects"
	}
	return emptyNotNil(s.Table, nil)
}

// Each value of the routed step's types that the fixed sequences reach crosses to the copy and back
// marked as Cores/Codec.lean marks it, so the Go encoding and the copy's agree field by field.
func TestDeliveryCodecRoundTrip(t *testing.T) {
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
	var (
		limits   []daemon.DeliveryLimits
		tellings []daemon.Telling
		states   []daemon.DeliveryState
		events   []daemon.DeliveryEvent
		effects  []daemon.DeliveryEffect
	)
	for _, run := range fixedRoutedSequences()[:4] {
		limits = append(limits, run.limits)
		s := run.start
		for i, e := range run.events {
			next, effs := daemon.StepDelivery(run.limits, s, e)
			events = append(events, e)
			effects = append(effects, effs...)
			tellings = append(tellings, next.Tellings...)
			if i%50 == 0 {
				states = append(states, next)
			}
			s = next
		}
	}
	if len(tellings) == 0 {
		t.Fatal("the fixed sequences reach no telling, so the round trip of Telling would carry nothing")
	}
	for _, err := range []error{
		leancodec.RoundTrip(leancopy.Delivery, leancopy.KindDeliveryLimits, limits, leancopy.PutDeliveryLimits,
			leancopy.GetDeliveryLimits, leancopy.MarkDeliveryLimits),
		leancodec.RoundTrip(leancopy.Delivery, leancopy.KindTelling, tellings, leancopy.PutTelling, leancopy.GetTelling,
			leancopy.MarkTelling),
		leancodec.RoundTrip(leancopy.Delivery, leancopy.KindDeliveryState, states, leancopy.PutDeliveryState,
			leancopy.GetDeliveryState, leancopy.MarkDeliveryState),
		leancodec.RoundTrip(leancopy.Delivery, leancopy.KindDeliveryEvent, events, leancopy.PutDeliveryEvent,
			leancopy.GetDeliveryEvent, leancopy.MarkDeliveryEvent),
		leancodec.RoundTrip(leancopy.Delivery, leancopy.KindDeliveryEffect, effects, leancopy.PutDeliveryEffect,
			leancopy.GetDeliveryEffect, leancopy.MarkDeliveryEffect),
	} {
		if err != nil {
			t.Error(err)
		}
	}
}
