package sim

import (
	"bytes"
	"embed"
	"fmt"
	"math/big"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
)

// The aggregate (settledThrough and settledBasis) must commit inside the transaction that
// discharges the last obligation (Main, v34 and the R36 correction), so no replay prefix can end
// after the discharging row and before the aggregate.
//
// testdata holds MBT witnesses from two of ImplA1's pins, each cut at one step:
//
//	n7-aggregate/       from 9787512e7b4b, where the aggregate always lands in a later step.
//	n7-aggregate-fixed/ from 7ac13f727a49, where an accepted report commits it with its own row.
//
// The same check runs over both, so it is a control rather than a snapshot of one pin: it must
// find the split on the first and not on the second.
//
//go:embed testdata/n7-aggregate/*.itf.json testdata/n7-aggregate-fixed/*.itf.json
var n7Aggregate embed.FS

func aggregateTrace(t *testing.T, name string) modelreplay.Trace {
	t.Helper()
	data, err := n7Aggregate.ReadFile("testdata/" + name)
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

// rowsAdded is the kinds the step at i appended. The log is append-only, so what state i holds
// beyond state i-1 is what its transaction committed.
func rowsAdded(t *testing.T, trace modelreplay.Trace, i int) []string {
	t.Helper()
	before, now := kindsOfLog(t, trace.States[i-1]), kindsOfLog(t, trace.States[i])
	if len(now) < len(before) {
		t.Fatalf("state %d holds %d rows after %d: the log is not append-only", i, len(now), len(before))
	}
	return now[len(before):]
}

// aggregateOf renders settledThrough and settledBasis so two states can be compared. Neither is a
// log row: they are the state a replay rebuilds, and the question is which transaction writes them.
func aggregateOf(t *testing.T, st modelreplay.State) string {
	t.Helper()
	var out []string
	for _, name := range []string{"settledThrough", "settledBasis"} {
		m, ok := st.Vars[protocolVar+name].(modelreplay.Map)
		if !ok {
			t.Fatalf("the model state has no %s map", name)
		}
		for _, e := range m {
			out = append(out, fmt.Sprintf("%s[%v]=%v", name, e.Key, e.Value))
		}
	}
	slices.Sort(out)
	return fmt.Sprint(out)
}

// splitAt says whether the step at i leaves a replay prefix between a discharge and the aggregate:
// the aggregate moves, and the step commits no row of its own beyond the evidence_settled marker.
func splitAt(t *testing.T, trace modelreplay.Trace, i int) bool {
	t.Helper()
	if aggregateOf(t, trace.States[i]) == aggregateOf(t, trace.States[i-1]) {
		return false
	}
	for _, kind := range rowsAdded(t, trace, i) {
		if kind != "evidence_settled" {
			return false
		}
	}
	return true
}

// A discharging report commits the aggregate in its own transaction.
func TestAggregateSettlesInTheDischargingTransaction(t *testing.T) {
	for _, tc := range []struct {
		pin, file string
		wantSplit bool
	}{
		{"9787512e7b4b", "n7-aggregate/witness_settleEvidence.itf.json", true},
		{"7ac13f727a49", "n7-aggregate-fixed/witness_atomicReport.itf.json", false},
	} {
		t.Run(tc.pin, func(t *testing.T) {
			trace := aggregateTrace(t, tc.file)
			discharges, splits, last := 0, 0, ""
			for i := 1; i < len(trace.States); i++ {
				if slices.Contains(rowsAdded(t, trace, i), "processes_ended") {
					discharges++
				}
				if splitAt(t, trace, i) {
					splits++
					last = fmt.Sprintf("step %d (%s) moved the aggregate writing only %v, after %v",
						i, trace.States[i].Action, rowsAdded(t, trace, i), rowsAdded(t, trace, i-1))
				}
			}
			// A witness that never discharges proves nothing either way: it would report no
			// split because it reached no settlement at all.
			if discharges == 0 {
				t.Fatalf("%s: the witness commits no processes_ended row, so it never reaches a discharge; "+
					"a clean result here would mean nothing", tc.pin)
			}
			switch {
			case splits > 0 && !tc.wantSplit:
				t.Fatalf("%s: %s", tc.pin, last)
			case splits == 0 && tc.wantSplit:
				t.Fatalf("%s settles in the discharging transaction, but it is the pin kept as the failing case; "+
					"a check that cannot fail proves nothing", tc.pin)
			}
		})
	}
}

// A discharge that writes no evidence row of its own - a fence, an abort closing the last open
// right, or one of the four OS actions - is not checked here. Main ruled on 2026-12-27 that the
// atomic boundary is the final durable discharge and never the OS action, and ImplA1 states that
// an authenticated fence clears the wait by itself. Those two are checked by their own scripted
// witnesses in scripted_check_test.go, and the kill rules in model_rules_check_test.go.

// settledThrough is the generation the incarnation's wait is cleared through.
func settledThrough(t *testing.T, st modelreplay.State, inc int64) int64 {
	t.Helper()
	m, ok := st.Vars[protocolVar+"settledThrough"].(modelreplay.Map)
	if !ok {
		t.Fatal("the model state has no settledThrough map")
	}
	for _, e := range m {
		if k, ok := e.Key.(*big.Int); ok && k.Int64() == inc {
			return num(e.Value)
		}
	}
	t.Fatalf("settledThrough has no incarnation %d", inc)
	return 0
}
