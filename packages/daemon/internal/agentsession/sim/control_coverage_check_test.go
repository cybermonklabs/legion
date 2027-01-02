package sim

import (
	"bytes"
	"embed"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// The coverage check's control: a stop that completes while a child is still live, with nothing
// covering it. The trace is generated only from committed sources by
// modelcontrols/completes-over-live-child.sh: the model's completesOverLiveChildRefusedTest
// (clean: tryComplete refused while c1 is live), its faults/complete-without-evidence.patch, and
// modelcontrols/completes-over-live-child.patch (the refused tryComplete becomes tryComplete then
// completeStop). This test passes only while the checker fails on that trace for exactly c1.
//
//go:embed testdata/n7-controls/*.itf.json
var n7Controls embed.FS

func TestTheCoverageCheckCatchesACompletionOverALiveChild(t *testing.T) {
	data, err := n7Controls.ReadFile("testdata/n7-controls/completesOverLiveChild.itf.json")
	if err != nil {
		t.Fatal(err)
	}
	trace, err := modelreplay.ReadITF(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	done := firstWith(t, trace, func(e entry) bool { return e.Kind == "stop_complete" })
	if done < 0 {
		t.Fatal("the mutated run never completes its stop, so it cannot show the check failing on a completion")
	}
	s, err := readModel(trace.States[done].Vars)
	if err != nil {
		t.Fatal(err)
	}
	live := false
	for _, p := range s.PhysicalLive {
		if p.Call == "c1" {
			live = true
		}
	}
	if !live {
		t.Fatalf("c1 is not live when the stop completes (%v), so the trace is not the fault this control needs", s.PhysicalLive)
	}
	n, violations := uncoveredAtCompletion(t, "completesOverLiveChild", trace)
	if n != 1 || len(violations) != 1 || !strings.Contains(violations[0], `(call "c1")`) {
		t.Fatalf("the coverage check read %d completion(s) and reported %v; want exactly one violation naming c1", n, violations)
	}
	t.Logf("the coverage check fails as it must: %s", violations[0])
}
