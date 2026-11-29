//go:build leanclassify

package classify

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// SpikeB's counterexample to the unconditional #2379 property ("every order of a pull request's
// pushes gives the pushes-first judgement"), on both implementations: h3's settlements c (A:1 at
// generation 5), c2 (A:1, B:1 at generation 3) and c again leave generation 5 when the push
// h2..h3 comes first, and generation 3 when it comes last, because inside the open head run the
// second c is a redelivery (redundantSettlement) and takes no step. The test pins what both
// implementations do today and that they agree; it does not say which answer is right.
func TestPushOrderChangesTheGenerationOnBothImplementations(t *testing.T) {
	red := record.PullRequest{HeadSHA: "h2", CheckedHead: "h2", Failing: []string{"ci"},
		CheckRuns: []record.AttemptRun{{Name: "ci", ID: 1}}, Generation: 1}
	c := SettlementCandidate{Head: "h3", CheckRuns: []record.AttemptRun{{Name: "A", ID: 1}}, Generation: 5, Snapshot: "c",
		Failing: []string{}, Cancelled: []string{}}
	c2 := SettlementCandidate{Head: "h3", CheckRuns: []record.AttemptRun{{Name: "A", ID: 1}, {Name: "B", ID: 1}}, Generation: 3,
		Snapshot: "c2", Failing: []string{}, Cancelled: []string{}}
	push := pushed(record.ClassifiedPush{SHA: "h3", Before: "h2"})
	settlements := []runFact{arrives("h3"), {settlement: &c}, {settlement: &c2}, {settlement: &c}}
	orders := map[string][]runFact{
		"push first": append([]runFact{push}, settlements...),
		"push last":  append(append([]runFact{}, settlements...), push),
	}
	want := map[string]int64{"push first": 5, "push last": 3}
	for name, facts := range orders {
		goPR, leanPR := red, red
		for _, f := range facts {
			goPR, _ = goDeliver(f, goPR)
			leanPR, _ = leanDeliver(f, leanPR)
		}
		if !reflect.DeepEqual(goPR, leanPR) {
			t.Fatalf("%s: the implementations differ:\n go   %#v\n lean %#v", name, goPR, leanPR)
		}
		if goPR.Run != nil || goPR.CheckedHead != "h3" || goPR.Generation != want[name] {
			t.Errorf("%s: run open %v, checked %q, generation %d; want closed at h3, generation %d",
				name, goPR.Run != nil, goPR.CheckedHead, goPR.Generation, want[name])
		}
		t.Logf("%s: checked %q generation %d snapshot %q (Go and Lean alike)", name, goPR.CheckedHead, goPR.Generation, goPR.Snapshot)
	}
}
