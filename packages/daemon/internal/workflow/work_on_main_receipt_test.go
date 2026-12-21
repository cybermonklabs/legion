package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A and B and implements nothing; its own pull request merged, so its own work is on main
// and the report alone decides its step. Its reviewer completed with its verdict fail, its report
// failing both, and neither one's work is on main. A stands done, finished past its own steps, and
// B stands passed. This return sends B back and passes over A, which it starts no second time: it
// starts no task that does not stand passed. A fail keeps the receipt of what the return of it did
// (record.Attestation.ReturnedFor, record.Receipt): B's answers that a return was made, A's that
// none was, under the identity of each fail. A later settle reads those answers to tell a rejection
// that returned an input from fail evidence a request for changes on GitHub wrote beside a report
// that returned nothing (core/workflow's returnedFailure).
//
// The fault it catches is a receipt of a return written on every input a report names, before the
// check that the input still stands passed, which answers for a return this one never made.
func TestAReturnKeepsItsReceiptOnlyOnTheInputsItSendsBack(t *testing.T) {
	t.Parallel()
	f, pr := attesterReported(t, attesterReport{verdict: "fail", failed: []string{"a", "b"}, done: []string{"a"}, ownMerged: true}, "a", "b")
	before := tasksOf(t, f.pool, f.engine, f.issue.Key)
	mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
	after := tasksOf(t, f.pool, f.engine, f.issue.Key)
	if b := after["b"]; b.State != record.TaskRunning || b.Counts.Pass != before["b"].Counts.Pass+1 {
		t.Fatalf("B after the comment = state %s, pass %d (was %d); want it back with its implementer once: it stood passed and its work is off main",
			b.State, b.Counts.Pass, before["b"].Counts.Pass)
	}
	if a := after["a"]; a.Counts.Pass != before["a"].Counts.Pass {
		t.Fatalf("A after the comment has pass %d (was %d); want no second start: it stands done, not passed",
			a.Counts.Pass, before["a"].Counts.Pass)
	}
	receipts := receiptsOf(t, f, "c")
	if want := receiptOf(t, f, "b", "c", true); receipts["b"] != want {
		t.Errorf("B's fail keeps the receipt %q, want %q: this return sent B back", receipts["b"], want)
	}
	if want := receiptOf(t, f, "a", "c", false); receipts["a"] != want {
		t.Errorf("A's fail keeps the receipt %q, want %q: this return sent A back nowhere", receipts["a"], want)
	}
}
