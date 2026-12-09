package wakepace

//ci:reads packages/daemon/internal/wakepace/holdmodel/** TestCapacityHoldModelAgreesWithTheCode generates traces from the real model

import (
	"fmt"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
)

// Evidence at 5dd96109: production Limiter and Pacer on the package's paceClock.
// A model-monitor failure is reported separately from an actual Go state difference.
func TestCapacityHoldModelAgreesWithTheCode(t *testing.T) {
	q := modelreplay.Quint(t)
	for _, name := range []string{"share", "leave", "bind", "mark", "jitter", "empty", "detach", "reenter", "late", "gone", "out", "partial_refill", "unrestricted"} {
		t.Run(name, func(t *testing.T) {
			opts := modelreplay.RunOptions{Main: "packages/daemon/internal/wakepace/holdmodel/replay.qnt", Module: "hold_replay_" + name,
				Seed: "0x626605", Traces: 1, Samples: 1, Steps: 12}
			if name == "unrestricted" {
				opts.Traces, opts.Samples, opts.Steps = 4, 100, 24
			}
			t.Logf("model=%s seed=%s traces=%d samples=%d steps=%d", opts.Module, opts.Seed, opts.Traces, opts.Samples, opts.Steps)
			for _, trace := range q.Run(t, opts) {
				r := &holdReplay{clock: newPaceClock()}
				modelreplay.Replay(t, trace, r.step)
			}
		})
	}
	for _, c := range []struct {
		name        string
		rate, burst int
	}{
		{"one", 1, 1}, {"two", 1, 2}, {"zero_burst", 1, 0}, {"negative_burst", 1, -1}, {"off", 0, 1}, {"negative_rate", -1, 1},
	} {
		t.Run("limiter_"+c.name, func(t *testing.T) {
			opts := modelreplay.RunOptions{Main: "packages/daemon/internal/wakepace/holdmodel/replay.qnt", Module: "hold_replay_limiter_" + c.name,
				Seed: "0x626605", Traces: 1, Samples: 1, Steps: 8}
			var spread time.Duration
			l := New(c.rate, c.burst, func(time.Duration) time.Duration { return spread })
			for _, trace := range q.Run(t, opts) {
				modelreplay.Replay(t, trace, func(st modelreplay.State) error {
					want := holdRecord(holdValue(st.Vars, "s"))
					if st.Index > 0 {
						spread = time.Duration(holdNumber(holdPick(st, "spread"))) * 30 * time.Second
						at := holdTime(holdNumber(holdPick(st, "at")))
						got := l.Reserve(at)
						reservations := holdList(want["reservations"])
						expected := holdTime(holdNumber(holdRecord(reservations[0])["at"]))
						if !got.Equal(expected) {
							return fmt.Errorf("Reserve(%s): Go=%s model=%s", at, got, expected)
						}
					}
					if holdTicks(l.tat) != holdNumber(want["tat"]) || l.burst != holdNumber(want["burst"]) || int(l.Interval()/(30*time.Second)) != holdNumber(want["interval"]) {
						return fmt.Errorf("limiter: Go tat=%d burst=%d interval=%s model tat=%v burst=%v interval=%v", holdTicks(l.tat), l.burst, l.Interval(), want["tat"], want["burst"], want["interval"])
					}
					return nil
				})
			}
		})
	}
	t.Log("INTERFACE GAP, not agreement: 5dd96109 has no wakepace.Hold, v50 dated capacityRefusals payload/sink, CapacityHoldEnded, admission capacity gates, state fields or hold log hooks. Owner p8: TestTheHoldsStateTable; TestEachNewCapacityRefusalOfAClaimReachesTheHoldOnce; TestACapacityHoldAdmitsNothingAndCountsWhatItHolds; TestTheEndOfAHoldRunsAnAdmissionPass; TestTheStateGivesTheHoldItsCauseAndItsCounts; TestAHoldLogsOneLineAtItsStartAndOneAtItsEnd. Late/expired/stale hold timer and v50 payload cases run in the Quint regressions and need p8's real APIs for a Go comparison.")
}

type holdReplay struct {
	clock  *paceClock
	p      *Pacer
	places [2]*Place
	jitter time.Duration
	// Observed production callback invocations, never computed pacing state.
	arrivals []holdArrival
}

type holdArrival struct {
	id, bind int
	let      Let
}

func (r *holdReplay) step(st modelreplay.State) error {
	if broken := holdValue(st.Vars, "broken").(modelreplay.Set); len(broken) != 0 {
		return fmt.Errorf("model monitor failed before Go comparison: %v", broken)
	}
	want := holdRecord(holdValue(st.Vars, "s"))
	queries := holdRecord(holdValue(st.Vars, "queries"))
	e := "init"
	if st.Index > 0 {
		e = holdPick(st, "e").(string)
		r.jitter = time.Duration(holdNumber(holdPick(st, "jitter"))) * 30 * time.Second
	}
	switch e {
	case "init":
		rate := 1
		if holdNumber(want["interval"]) == 0 {
			rate = 0
		}
		l := New(rate, holdNumber(want["burst"]), func(time.Duration) time.Duration { return r.jitter })
		r.p = NewPacer(l, r.clock.Now, r.clock.At)
	case "first", "second":
		outs := holdList(want["outs"])
		var id int
		if len(outs) > 0 {
			id = holdNumber(holdRecord(outs[0])["id"])
		} else {
			// Slot choice only stores the real pointer; Join decides its release.
			qs := holdList(want["queues"])
			q := 0
			if e == "first" {
				q = 1
			}
			line := holdList(qs[q])
			id = holdNumber(line[len(line)-1])
		}
		q := Second
		if e == "first" {
			q = First
		}
		r.places[id] = r.p.Join(q)
	case "tick":
		r.clock.advance(30 * time.Second)
	case "late":
		r.clock.late(2 * time.Minute)
	case "elapse":
		// Clock input only: expose the interval before a delayed timer runs.
		r.clock.mu.Lock()
		r.clock.now = r.clock.now.Add(2 * time.Minute)
		r.clock.mu.Unlock()
	case "service":
		r.clock.advance(0)
	case "bind0", "bind1", "rebind0", "rebind1", "detach0", "detach1":
		id := 0
		if strings.HasSuffix(e, "1") {
			id = 1
		}
		tag := 1
		if strings.HasPrefix(e, "rebind") {
			tag = 2
		}
		var release func(Let)
		if !strings.HasPrefix(e, "detach") {
			release = func(l Let) { r.arrivals = append(r.arrivals, holdArrival{id, tag, l}) }
		}
		got, out := r.places[id].Bind(release)
		if out != want["queryLet"].(bool) {
			return fmt.Errorf("%s Bind out Go=%t model=%v", e, out, want["queryLet"])
		}
		if out && (holdTicks(got.At) != holdNumber(want["queryAt"]) || got.Turns != holdNumber(want["queryTurns"]) || int(got.Queue) != holdNumber(want["queryQueue"])) {
			return fmt.Errorf("%s Bind let Go=%+v model=%v", e, got, want)
		}
	case "leave0", "leave1":
		id := 0
		if strings.HasSuffix(e, "1") {
			id = 1
		}
		r.places[id].Leave()
	case "mark0", "mark1":
		id := 0
		if strings.HasSuffix(e, "1") {
			id = 1
		}
		if got := r.places[id].Mark(); got != want["queryMark"].(bool) {
			return fmt.Errorf("%s Mark Go=%t model=%v", e, got, want["queryMark"])
		}
	case "callback0", "callback1":
		index := 0
		if e == "callback1" {
			index = 1
		}
		if index >= len(r.arrivals) {
			return fmt.Errorf("%s: no production callback arrived", e)
		}
		expected := holdList(want["called"])
		if len(expected) != 1 || !holdSameArrival(r.arrivals[index], holdRecord(expected[0])) {
			return fmt.Errorf("%s callback Go=%v model=%v", e, r.arrivals[index], expected)
		}
		r.arrivals = slices.Delete(r.arrivals, index, index+1)
	default:
		return fmt.Errorf("unmapped replay input %q (missing API is not agreement)", e)
	}
	p := r.p
	if holdTicks(r.clock.Now()) != holdNumber(want["now"]) || holdTicks(p.limiter.tat) != holdNumber(want["tat"]) || p.held != want["held"].(bool) || holdTicks(p.pending) != holdNumber(want["pending"]) || p.turns != holdNumber(want["turns"]) || min(p.run, 3) != holdNumber(want["firstRun"]) {
		return fmt.Errorf("input %s pacer Go now=%d tat=%d held=%t pending=%d turns=%d run=%d; model now=%v tat=%v held=%v pending=%v turns=%v run=%v", e, holdTicks(r.clock.Now()), holdTicks(p.limiter.tat), p.held, holdTicks(p.pending), p.turns, p.run, want["now"], want["tat"], want["held"], want["pending"], want["turns"], want["firstRun"])
	}
	qs := holdList(want["queues"])
	for q := range 2 {
		line := holdList(qs[q])
		if len(line) != len(p.queues[q]) {
			return fmt.Errorf("input %s queue %d length Go=%d model=%d", e, q, len(p.queues[q]), len(line))
		}
		for i, value := range line {
			id := holdNumber(value)
			if p.queues[q][i] != r.places[id] {
				return fmt.Errorf("input %s queue %d position %d differs from place %d", e, q, i, id)
			}
		}
	}
	ps := holdList(want["places"])
	for id, pl := range r.places {
		expected := holdRecord(ps[id])
		status := expected["state"].(string)
		if pl == nil {
			if status != "free" {
				return fmt.Errorf("place %d absent in Go, model=%s", id, status)
			}
			continue
		}
		gotState := "wait"
		if pl.state == stateGone {
			gotState = "gone"
		}
		if pl.state == stateLetOut {
			gotState = "out"
		}
		if gotState != status || int(pl.Queue()) != holdNumber(expected["queue"]) || pl.joined != holdNumber(expected["joined"]) {
			return fmt.Errorf("input %s place %d Go state=%s queue=%d joined=%d model=%v", e, id, gotState, pl.Queue(), pl.joined, expected)
		}
		let, out := pl.Let()
		if out != (status == "out") || (out && (holdTicks(let.At) != holdNumber(expected["at"]) || let.Turns != holdNumber(expected["turns"]) || int(let.Queue) != holdNumber(expected["queue"]))) {
			return fmt.Errorf("input %s Let(%d) Go=%+v,%t model=%v", e, id, let, out, expected)
		}
		at := holdNumber(holdList(queries["at"])[id])
		if got := holdTicks(pl.Estimate()); got != at {
			return fmt.Errorf("input %s Estimate(%d) Go=%d model=%d", e, id, got, at)
		}
		for other, op := range r.places {
			if op == nil {
				continue
			}
			expectedBefore := holdList(holdList(queries["before"])[id])[other].(bool)
			if got := pl.Before(op); got != expectedBefore {
				return fmt.Errorf("input %s Before(%d,%d) Go=%t model=%t", e, id, other, got, expectedBefore)
			}
		}
		otherPacer := NewPacer(New(1, 1, nil), r.clock.Now, r.clock.At)
		if pl.Before(otherPacer.Join(Second)) {
			return fmt.Errorf("Before accepts another pacer")
		}
	}
	callbacks := holdList(want["callbacks"])
	if len(callbacks) != len(r.arrivals) {
		return fmt.Errorf("input %s production callbacks=%v model=%v", e, r.arrivals, callbacks)
	}
	for i, value := range callbacks {
		if !holdSameArrival(r.arrivals[i], holdRecord(value)) {
			return fmt.Errorf("input %s callback %d Go=%v model=%v", e, i, r.arrivals[i], value)
		}
	}
	wantTimers := 0
	if p.held {
		wantTimers = 1
	}
	if got := r.clock.waitingTimers(); got != wantTimers {
		return fmt.Errorf("timers Go=%d model=%d", got, wantTimers)
	}
	return nil
}

func holdSameArrival(a holdArrival, b modelreplay.Record) bool {
	return a.id == holdNumber(b["id"]) && a.bind == holdNumber(b["bind"]) && holdTicks(a.let.At) == holdNumber(b["at"]) && int(a.let.Queue) == holdNumber(b["queue"]) && a.let.Turns == holdNumber(b["turns"])
}
func holdTime(n int) time.Time { return origin.Add(time.Duration(n-1) * 30 * time.Second) }
func holdTicks(t time.Time) int {
	if t.IsZero() {
		return 0
	}
	return int(t.Sub(origin)/(30*time.Second)) + 1
}
func holdNumber(v modelreplay.Value) int                { return int(v.(*big.Int).Int64()) }
func holdRecord(v modelreplay.Value) modelreplay.Record { return v.(modelreplay.Record) }
func holdList(v modelreplay.Value) []modelreplay.Value  { return v.(modelreplay.List) }
func holdValue(r modelreplay.Record, name string) modelreplay.Value {
	var v modelreplay.Value
	count := 0
	for k, x := range r {
		if k == name || strings.HasSuffix(k, "::"+name) {
			v = x
			count++
		}
	}
	if count != 1 {
		panic(fmt.Sprintf("expected one %s, got %d", name, count))
	}
	return v
}
func holdPick(st modelreplay.State, name string) modelreplay.Value {
	return holdValue(st.NondetPicks, name).(modelreplay.Variant).Value
}
