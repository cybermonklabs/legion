package sim

import (
	"bytes"
	"embed"
	"math/big"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// The generation advance, read from the model's own scripted runs at ImplA1's
// 5dd64cb6fb953dc1cecf2364d64adfa72ae06c80 (scripted-witness.sh). Main's sequence: generation 1
// active; a stop takes its cut; endProcesses(1); the report and the aggregate; the stop completes;
// only then is generation 2 reserved and its call started. Every check below reads rows and state
// from the trace, never the run's own expects.
//
//go:embed testdata/n7-advance/*.itf.json
var n7Advance embed.FS

func advanceTrace(t *testing.T, run string) modelreplay.Trace {
	t.Helper()
	data, err := n7Advance.ReadFile("testdata/n7-advance/" + run + ".itf.json")
	if err != nil {
		t.Fatal(err)
	}
	trace, err := modelreplay.ReadITF(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return trace
}

// genOf is the generation the model has opened for an incarnation.
func genOf(t *testing.T, st modelreplay.State, inc int64) int64 {
	t.Helper()
	m, ok := st.Vars[protocolVar+"gen"].(modelreplay.Map)
	if !ok {
		t.Fatal("the model state has no gen map")
	}
	for _, e := range m {
		if k, ok := e.Key.(*big.Int); ok && k.Int64() == inc {
			return num(e.Value)
		}
	}
	t.Fatalf("gen has no incarnation %d", inc)
	return 0
}

// firstWith is the first state whose step appended a row satisfying match, or -1.
func firstWith(t *testing.T, trace modelreplay.Trace, match func(entry) bool) int {
	t.Helper()
	for i := 1; i < len(trace.States); i++ {
		for _, e := range addedEntries(t, trace, i) {
			if match(e) {
				return i
			}
		}
	}
	return -1
}

// No step of any of the three runs appends a launch_reserved while a stop is pending.
func TestNoAdmissionWhileAStopIsPending(t *testing.T) {
	admissions := 0
	for _, run := range []string{"coveredGenerationAdvancesTest", "reserveRefusedDuringStopTest", "lostGenerationAdvancesTest"} {
		trace := advanceTrace(t, run)
		for i := 1; i < len(trace.States); i++ {
			before, err := readModel(trace.States[i-1].Vars)
			if err != nil {
				t.Fatal(err)
			}
			for _, e := range addedEntries(t, trace, i) {
				if e.Kind != "launch_reserved" {
					continue
				}
				admissions++
				if before.StopPending {
					t.Errorf("%s step %d appends launch_reserved for generation %d while a stop is pending", run, i, e.Generation)
				}
			}
		}
	}
	if admissions == 0 {
		t.Fatal("no run appends a launch_reserved, so this check enumerated nothing")
	}
}

// A stop that already holds the report and the aggregate still admits nothing: the run ends on the
// refused reservation, so its last state is the one the refusal left.
func TestAStopRefusesAdmissionEvenAfterTheReport(t *testing.T) {
	trace := advanceTrace(t, "reserveRefusedDuringStopTest")
	last := trace.States[len(trace.States)-1]
	s, err := readModel(last.Vars)
	if err != nil {
		t.Fatal(err)
	}
	if !s.StopPending {
		t.Fatal("the run's last state has no stop pending, so it does not test admission during a stop")
	}
	reported := false
	for _, e := range s.Log {
		if e.Kind == "processes_ended" && e.Generation == 1 {
			reported = true
		}
		if e.Kind == "launch_reserved" && e.Generation >= 2 {
			t.Errorf("generation %d was reserved during the stop", e.Generation)
		}
	}
	if !reported {
		t.Fatal("the run holds no report for generation 1, so the refusal is not shown after the report")
	}
	if got := settledThrough(t, last, 1); got != 1 {
		t.Errorf("the aggregate is settledThrough %d at the refusal, want 1", got)
	}
	if got := genOf(t, last, 1); got != 1 {
		t.Errorf("the model opened generation %d during the stop", got)
	}
}

// generation 2 is reserved only after the stop completes, its reaper is handed off, and its call
// starts in it; generation 1's evidence is dated after its process lived.
func TestACoveredGenerationAdvancesOnlyAfterTheStop(t *testing.T) {
	trace := advanceTrace(t, "coveredGenerationAdvancesTest")
	reported := firstWith(t, trace, func(e entry) bool { return e.Kind == "processes_ended" && e.Generation == 1 })
	done := firstWith(t, trace, func(e entry) bool { return e.Kind == "stop_complete" })
	reserved := firstWith(t, trace, func(e entry) bool { return e.Kind == "launch_reserved" && e.Generation == 2 })
	switch {
	case reported < 0 || done < 0 || reserved < 0:
		t.Fatalf("the run lacks a step: report %d, stop_complete %d, generation 2 reserved %d", reported, done, reserved)
	case !(reported < done && done < reserved):
		t.Fatalf("order is report %d, stop_complete %d, generation 2 reserved %d; want them in that order", reported, done, reserved)
	}
	if got := settledThrough(t, trace.States[done-1], 1); got != 1 {
		t.Errorf("the aggregate is settledThrough %d before the stop completes, want 1", got)
	}
	g2 := -1
	var instance int64
	for _, e := range addedEntries(t, trace, reserved) {
		if e.Kind == "launch_reserved" && e.Generation == 2 {
			instance = e.Instance
		}
	}
	for i := reserved; i < len(trace.States) && g2 < 0; i++ {
		s, err := readModel(trace.States[i].Vars)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range s.PhysicalLive {
			if p.Call != "" && p.Inc == 1 && p.Generation == 2 {
				if p.Instance != instance {
					t.Errorf("call %s runs in generation 2 instance %d, but generation 2 was reserved for instance %d",
						p.Call, p.Instance, instance)
				}
				g2 = i
			}
		}
	}
	if g2 < 0 {
		t.Fatal("no call process of generation 2 is ever live, so the advance does not reach a started call")
	}
	n, violations := uncoveredAtCompletion(t, "coveredGenerationAdvancesTest", trace)
	if n == 0 {
		t.Fatal("the run completes no stop for the coverage check to read")
	}
	for _, v := range violations {
		t.Error(v)
	}
	t.Logf("report at step %d, stop_complete at %d, generation 2 reserved at %d (instance %d), its call live at %d",
		reported, done, reserved, instance, g2)
}

// A lost generation also lets the next one open, and the trace says what is still live then.
func TestALostGenerationAdvances(t *testing.T) {
	trace := advanceTrace(t, "lostGenerationAdvancesTest")
	lost := firstWith(t, trace, func(e entry) bool { return e.Kind == "processes_lost" && e.Generation == 1 })
	reserved := firstWith(t, trace, func(e entry) bool { return e.Kind == "launch_reserved" && e.Generation == 2 })
	if lost < 0 || reserved < 0 || lost >= reserved {
		t.Fatalf("processes_lost for generation 1 at %d, generation 2 reserved at %d; want the loss first", lost, reserved)
	}
	s, err := readModel(trace.States[reserved].Vars)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("generation 1 lost at step %d, generation 2 reserved at %d; live then: %v", lost, reserved, s.PhysicalLive)
}
