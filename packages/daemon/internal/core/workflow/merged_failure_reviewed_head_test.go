package workflow

import "testing"

// A review step's failure of its own task, whose work is on main, stands and marks its row
// recorded; the row keeps the head the review read, as a pass or a failure that returns keeps it.
// The control is the same failure of work not on main, which returns the task and keeps the head.
func TestAStepsMergedFailureKeepsItsReviewedHead(t *testing.T) {
	t.Parallel()
	const head = "0123456789abcdef0123456789abcdef01234567"
	report := trCriticReport(head)
	report.Verdict, report.Summary = VerdictFail, "fails"
	for _, c := range []struct {
		name   string
		onMain bool
		marked bool
	}{
		{name: "own task on main", onMain: true, marked: true},
		{name: "control: own task not on main", onMain: false, marked: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := trReviewStep(false)
			start.Tasks[0].PassedHeadOnMain = c.onMain
			got, _ := Step(start, NewReport(200, report))
			row := rowAt(got.Rows, "r", 2, trCritic)
			if row.ReviewedHead != head || row.MainFailureRecorded != c.marked {
				t.Fatalf("the critic's row = ReviewedHead %q, marked %v; want %q, marked %v", row.ReviewedHead, row.MainFailureRecorded, head, c.marked)
			}
		})
	}
}
