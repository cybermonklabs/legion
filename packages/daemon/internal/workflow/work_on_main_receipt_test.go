package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A alone and implements nothing; its own pull request merged, so its own work is on main
// and the report alone decides its step. Its reviewer completed with its verdict fail, its report
// failing A, and A's work is off main, so this return sends A back. A fail keeps the receipt of the
// return made for it (record.Attestation.ReturnedFor), which a later settle reads to tell this
// rejection from fail evidence a request for changes on GitHub wrote beside a report that returned
// nothing (core/workflow's returnedFailure).
//
//   - A stands passed: this return sends it back, and its fail keeps the receipt.
//   - A stands at work already, where another attester's return of it left it: this return passes
//     over it and starts it no second time, so its fail keeps no receipt of a return this one never
//     made.
//
// The fault it catches is a receipt written on every input a report names, before the check that
// the input still stands passed, which makes a later request for changes join the attester again
// over work this return never sent back.
func TestAReturnKeepsItsReceiptOnlyOnTheInputsItSendsBack(t *testing.T) {
	t.Parallel()
	for _, atWork := range []bool{true, false} {
		name := "a stands at work, returned by another attester"
		if !atWork {
			name = "control: a stands passed, and this return sends it back"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := attesterReport{verdict: "fail", failed: []string{"a"}, ownMerged: true}
			if atWork {
				r.atWork = []string{"a"}
			}
			f, pr := attesterReported(t, r, "a")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
			receipt := receiptsOf(t, f, "c")["a"]
			if atWork {
				if receipt != "" || a.Counts.Pass != before.Counts.Pass {
					t.Fatalf("with A at work already, its fail keeps the receipt %q and A's pass is %d (was %d); want no receipt and no second start: "+
						"this return sent A back nowhere", receipt, a.Counts.Pass, before.Counts.Pass)
				}
				return
			}
			if want := returnKeyOf(t, f, "a", "c"); receipt != want || a.State != record.TaskRunning || a.Counts.Pass != before.Counts.Pass+1 {
				t.Fatalf("with A passed, its fail keeps the receipt %q and A = state %s, pass %d (was %d); want the receipt %q and A back with its "+
					"implementer once", receipt, a.State, a.Counts.Pass, before.Counts.Pass, want)
			}
		})
	}
}
