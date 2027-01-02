package sim

import (
	"bytes"
	"embed"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// lostChildCoveredBeforeCompletionTest at ImplA1's e1ae24b9e492c2823ce5eed2128901b221abba62: a
// generation is lost with its call process still live, the next generation is reserved over it,
// and the stop must account for that live process with group evidence for its instance before it
// completes. Read from the run's own trace, not from its expects.
//
//go:embed testdata/n7-lostchild/*.itf.json
var n7LostChild embed.FS

func TestALostLiveChildIsCoveredBeforeTheStopCompletes(t *testing.T) {
	data, err := n7LostChild.ReadFile("testdata/n7-lostchild/lostChildCoveredBeforeCompletionTest.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	trace, err := modelreplay.ReadITF(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	lost := firstWith(t, trace, func(e entry) bool { return e.Kind == "processes_lost" && e.Generation == 1 })
	reserved := firstWith(t, trace, func(e entry) bool { return e.Kind == "launch_reserved" && e.Generation == 2 })
	done := firstWith(t, trace, func(e entry) bool { return e.Kind == "stop_complete" })
	if lost < 0 || reserved < 0 || done < 0 || !(lost < reserved && reserved < done) {
		t.Fatalf("want loss, then generation 2 reserved, then stop_complete; got %d, %d, %d", lost, reserved, done)
	}

	// The case the run exists for: a generation-1 call process still live when generation 2 opens.
	atReserve, err := readModel(trace.States[reserved].Vars)
	if err != nil {
		t.Fatal(err)
	}
	var child process
	for _, p := range atReserve.PhysicalLive {
		if p.Call != "" && p.Inc == 1 && p.Generation == 1 {
			child = p
		}
	}
	if child.Call == "" {
		t.Fatalf("no generation-1 call process is live when generation 2 is reserved (%v), so the run does not test the case",
			atReserve.PhysicalLive)
	}

	// The step that ends it, and the group report for its instance committed no earlier.
	gone := -1
	for i := reserved; i < len(trace.States) && gone < 0; i++ {
		s, err := readModel(trace.States[i].Vars)
		if err != nil {
			t.Fatal(err)
		}
		still := false
		for _, p := range s.PhysicalLive {
			if p == child {
				still = true
			}
		}
		if !still {
			gone = i
		}
	}
	if gone < 0 || gone > done {
		t.Fatalf("the lost child %v is still live at stop_complete (step %d)", child, done)
	}
	group := firstWith(t, trace, func(e entry) bool {
		return e.Kind == "processes_ended" && e.Generation == 0 && e.Inc == child.Inc && e.Instance == child.Instance
	})
	if group < gone || group > done {
		t.Fatalf("the group report for instance %d is at step %d; the child left at %d and the stop completed at %d",
			child.Instance, group, gone, done)
	}

	before, err := readModel(trace.States[done-1].Vars)
	if err != nil {
		t.Fatal(err)
	}
	if len(before.PhysicalLive) != 0 {
		t.Errorf("processes still live when the stop completes: %v", before.PhysicalLive)
	}
	if got := settledBasis(t, trace.States[done-1], 1); got != "session_cgroup" {
		t.Errorf("the settlement's basis is %q, want session_cgroup: group evidence covered the lost generation", got)
	}
	if got := settledThrough(t, trace.States[done-1], 1); got < 2 {
		t.Errorf("settledThrough is %d at completion; the watermark covers generation 2's reservation too", got)
	}
	n, violations := uncoveredAtCompletion(t, "lostChildCoveredBeforeCompletionTest", trace)
	if n == 0 {
		t.Fatal("the coverage check read no completed stop")
	}
	for _, v := range violations {
		t.Error(v)
	}
	t.Logf("child %v lost at step %d, generation 2 reserved at %d over it, child gone at %d, group report for instance %d at %d, "+
		"stop_complete at %d, settledThrough %d", child, lost, reserved, gone, child.Instance, group, done,
		settledThrough(t, trace.States[done-1], 1))
}
