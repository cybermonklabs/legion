package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A alone and implements nothing; its own pull request merged, so its own work is on main
// and the report alone decides its step. Its reviewer completed with its verdict fail and named no
// failed task, and the evidence of its run holds a read of A, written while GitHub still decided the
// step. A is off main. A maintainer's comment settles the round: the fail names the step's one
// input, as the workflow core names it (namedFailed, attestationReport: "the one input of a failure
// that names none"), and the return sends A back to its implementer.
//
//   - The row keeps the report's empty list: the settlement resolves the sole input, and the move's
//     return sends it back, rather than deriving the inputs from the evidence again, which holds a
//     read and names none.
//   - The control is a row the release before 20261222010428 wrote, beside fail evidence of A: the
//     evidence names A, and the return sends it back as before.
//
// The fault it catches is a report-driven return that derives its inputs from the evidence again:
// the return of an implicit sole failed input finds none and errors.
func TestAReportDecidedReturnSendsBackTheInputItResolved(t *testing.T) {
	t.Parallel()
	for _, keeps := range []bool{true, false} {
		name := "the report names no failed input and the evidence holds a read"
		if !keeps {
			name = "control: a row the release before wrote, beside fail evidence"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := attesterReport{verdict: "fail", ownMerged: true, keeps: keeps, read: []string{"a"}}
			if !keeps {
				r.read, r.failed = nil, []string{"a"}
			}
			f, pr := attesterReported(t, r, "a")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			a := tasksOf(t, f.pool, f.engine, f.issue.Key)["a"]
			if a.State != record.TaskRunning || a.Counts.Pass != before.Counts.Pass+1 {
				t.Fatalf("A after the comment = state %s, pass %d (was %d); want it back with its implementer once: the fail names C's one input",
					a.State, a.Counts.Pass, before.Counts.Pass)
			}
		})
	}
}
