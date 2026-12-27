package sim

import (
	"bytes"
	"embed"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// testdata/n7-aggregate holds MBT traces Quint sampled from ImplA1's aggregate pin
// 9787512e7b4b82979fafb8b4d4bd966968759d31, each cut at the first step of one action.
//
//go:embed testdata/n7-aggregate/*.itf.json
var n7Aggregate embed.FS

func aggregateTrace(t *testing.T, action string) modelreplay.Trace {
	t.Helper()
	data, err := n7Aggregate.ReadFile("testdata/n7-aggregate/witness_" + action + ".itf.json")
	if err != nil {
		t.Fatal(err)
	}
	trace, err := modelreplay.ReadITF(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return trace
}

// kindsOfLog is the row kinds of a state's log, in order.
func kindsOfLog(t *testing.T, st modelreplay.State) []string {
	t.Helper()
	s, err := readModel(st.Vars)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(s.Log))
	for _, e := range s.Log {
		out = append(out, e.Kind)
	}
	return out
}

// The aggregate commits inside the transaction that discharges the last obligation (Main, v34 and
// the R36 correction), so no replay prefix can end after the discharging evidence row and before
// the evidence_settled that clears the wait.
//
// This FAILS against the pinned model, which settles in a later step, and that failure is the
// point: it is the control Main asked to keep for the gap. It must fail again if a corrected model
// reintroduces the gap.
func TestAggregateSettlesInTheDischargingTransaction(t *testing.T) {
	trace := aggregateTrace(t, "settleEvidence")
	n := len(trace.States)
	if n < 2 || trace.States[n-1].Action != "settleEvidence" {
		t.Fatalf("the witness ends with %q after %d states, want settleEvidence", trace.States[n-1].Action, n)
	}
	before, after := kindsOfLog(t, trace.States[n-2]), kindsOfLog(t, trace.States[n-1])
	if len(after) != len(before)+1 || after[len(after)-1] != "evidence_settled" {
		t.Fatalf("the settling step committed %v after %v; want it to add evidence_settled", after, before)
	}
	// The state before the aggregate is a prefix a replay can stop at. Its last row is the
	// evidence that discharged the incarnation, so the discharge and the aggregate are two
	// transactions, not one.
	if len(before) > 0 && before[len(before)-1] == "processes_ended" {
		t.Fatalf("a replay prefix ends between the discharging %s and the evidence_settled that clears the wait; "+
			"the aggregate must commit in the discharging transaction", before[len(before)-1])
	}
}
