package workflow

import "testing"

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
			start := trReviewStep()
			start.Tasks[0].PassedHeadOnMain = c.onMain
			got, _ := Step(start, NewReport(200, report))
			row := rowAt(got.Rows, "r", 2, trCritic)
			if row.ReviewedHead != head || row.MainFailureRecorded != c.marked {
				t.Fatalf("the critic's row = ReviewedHead %q, marked %v; want %q, marked %v", row.ReviewedHead, row.MainFailureRecorded, head, c.marked)
			}
		})
	}
}
