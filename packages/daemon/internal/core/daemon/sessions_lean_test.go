package daemon_test

import (
	"bytes"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/daemon/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/leancodec"
	"github.com/sjawhar/legion/daemon/internal/core/leanlink"
)

type composedStepFunc func(daemon.SessionsLimits, daemon.SessionsState, daemon.SessionsEvent) (daemon.SessionsState, []daemon.SessionsEffect)

// The planted faults of the composed comparison, each a subtest of TestSessionsStepAgreesWithLean:
// the four rules of the routing before its queue, a request dropped each way, an obligation dropped,
// a request given as the wrong event or passed out, a declared wait's work point given to the wrong
// core or owner-checked before its core acts, and a list of the state or of an effect answered empty
// and not nil.
var plantedComposedFaults = []composedFault{lifoQueue, partialCommit, foreignCheckAtPoint, immediateRequests, dropWake,
	dropWork, dropOpen, wakeAsNotice, requestPassesOut, waitToDelivery, waitCheckFirst, checkUnqueued, emptyStateList,
	emptyEffectList}

// The composed step and its Lean copy (Cores/Daemon/Sessions.lean) agree on the whole next state and
// every effect after each event of the fixed composed sequences; each planted fault in the routing
// makes them differ first at the first event where the fault answers otherwise than StepSessions,
// and the unchanged step passes in the same run.
func TestSessionsStepAgreesWithLean(t *testing.T) {
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
	for _, run := range fixedComposedSequences() {
		if i, diff := firstComposedDifference(t, run, daemon.StepSessions); i >= 0 {
			t.Fatalf("seed %d: the composed step and its Lean copy differ first at %s", run.seed, diff)
		}
	}
	for _, f := range plantedComposedFaults {
		t.Run(string(f), func(t *testing.T) {
			step := composedFaultedStep(f)
			run, want, ok := firstComposedChange(step)
			if !ok {
				t.Fatal("no fixed composed sequence has an event this fault changes")
			}
			got, diff := firstComposedDifference(t, run, step)
			if got != want {
				t.Fatalf("seed %d: the faulted step first differs from the copy at event %d, want event %d, the first it changes\n%s",
					run.seed, got, want, diff)
			}
			t.Logf("seed %d: the faulted step first differs from the copy at event %d, the first event it changes", run.seed, got)
		})
	}
}

// The deep run's target: the comparison over the composed sequences that new seeds draw.
func FuzzSessionsStepAgreesWithLean(f *testing.F) {
	f.Add(uint64(0x6532))
	f.Fuzz(func(t *testing.T, seed uint64) {
		if !leanlink.Available {
			t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
		}
		l, start, evs := composedSequence(seed)
		run := composedRun{seed: seed, limits: l, start: start, events: evs}
		if i, diff := firstComposedDifference(t, run, daemon.StepSessions); i >= 0 {
			t.Fatalf("seed %d: the composed step and its Lean copy differ first at %s", seed, diff)
		}
	})
}

// firstComposedDifference runs the events of run through step and through the Lean copy, both from its
// start, and compares the bytes of the whole next state and of the effects after each event; a list
// of the Go answer that is empty and not nil counts as a difference too, since the bytes cannot tell
// it from nil. It answers the index of the first event at which they differ, -1 where none does,
// and both sides there.
func firstComposedDifference(t *testing.T, run composedRun, step composedStepFunc) (int, string) {
	t.Helper()
	h, err := leancopy.Sessions.Load(leancopy.EncodeSessionsRun(run.limits, run.start))
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	s := run.start
	for i, e := range run.events {
		next, effects := step(run.limits, s, e)
		got, err := h.Step(leancopy.EncodeSessionsEvent(e))
		if err != nil {
			t.Fatalf("event %d, %+v: %v", i, e, err)
		}
		if list := composedEmptyNotNil(next, effects); list != "" {
			return i, fmt.Sprintf("event %d, %+v: the Go step answered %s as an empty list that is not nil", i, e, list)
		}
		if !bytes.Equal(got, leancopy.EncodeSessionsStep(next, effects)) {
			leanNext, leanEffects, err := leancopy.DecodeSessionsStep(got)
			return i, fmt.Sprintf("event %d, %+v:\nGo   %+v\n     %+v\nLean %+v\n     %+v (%v)",
				i, e, next, effects, leanNext, leanEffects, err)
		}
		s = next
	}
	return -1, ""
}

// composedEmptyNotNil names a list of the composed answer, at any depth of the state of either core,
// that is empty and not nil, "" where none is: the bytes cannot tell it from nil.
func composedEmptyNotNil(s daemon.SessionsState, effects []daemon.SessionsEffect) string {
	if p := emptyNotNilIn(reflect.ValueOf(effects), "the effects"); p != "" {
		return p
	}
	return emptyNotNilIn(reflect.ValueOf(s), "the state")
}

func emptyNotNilIn(v reflect.Value, path string) string {
	switch v.Kind() {
	case reflect.Slice:
		if !v.IsNil() && v.Len() == 0 {
			return path
		}
		for i := range v.Len() {
			if p := emptyNotNilIn(v.Index(i), fmt.Sprintf("%s[%d]", path, i)); p != "" {
				return p
			}
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if p := emptyNotNilIn(v.Field(i), path+"."+v.Type().Field(i).Name); p != "" {
				return p
			}
		}
	}
	return ""
}

// Each value of the composed step's types that the fixed sequences reach crosses to the copy and back
// marked as Cores/Codec.lean marks it, so the Go encoding and the copy's agree field by field.
func TestSessionsCodecRoundTrip(t *testing.T) {
	if !leanlink.Available {
		t.Skip("built without the tags leancopy and cgo, so no Lean copy is linked")
	}
	var (
		limits  []daemon.SessionsLimits
		states  []daemon.SessionsState
		events  []daemon.SessionsEvent
		effects []daemon.SessionsEffect
	)
	for _, run := range fixedComposedSequences()[:4] {
		limits = append(limits, run.limits)
		s := run.start
		for i, e := range run.events {
			next, effs := daemon.StepSessions(run.limits, s, e)
			events = append(events, e)
			effects = append(effects, effs...)
			if i%50 == 0 {
				states = append(states, next)
			}
			s = next
		}
	}
	for _, err := range []error{
		leancodec.RoundTrip(leancopy.Sessions, leancopy.KindSessionsLimits, limits, leancopy.PutSessionsLimits,
			leancopy.GetSessionsLimits, leancopy.MarkSessionsLimits),
		leancodec.RoundTrip(leancopy.Sessions, leancopy.KindSessionsState, states, leancopy.PutSessionsState,
			leancopy.GetSessionsState, leancopy.MarkSessionsState),
		leancodec.RoundTrip(leancopy.Sessions, leancopy.KindSessionsEvent, events, leancopy.PutSessionsEvent,
			leancopy.GetSessionsEvent, leancopy.MarkSessionsEvent),
		leancodec.RoundTrip(leancopy.Sessions, leancopy.KindSessionsEffect, effects, leancopy.PutSessionsEffect,
			leancopy.GetSessionsEffect, leancopy.MarkSessionsEffect),
	} {
		if err != nil {
			t.Error(err)
		}
	}
}
