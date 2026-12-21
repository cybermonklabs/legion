package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A alone and implements nothing, joined at headOne. Its reviewer read A at headOne and
// completed with its verdict pass at headOne, while A was off main and GitHub decided C's step.
// Then the base holds A's passed head: every input C attests is on main, and the report alone
// decides C's step (githubDecides). But the report decided only for the head the review read: where
// C's pull request left its joined head (a push outside Legion to headTwo), its pass no longer
// stands for the new head, and C joins again for a fresh review (the workflow core's
// settleAttestations: left, rejoinAttester, core/workflow/attest.go:1236-1241). So a maintainer's
// comment records no pass of A by C, moves C nowhere, and puts C's step in a new join. Two
// controls: C's pull request at its joined head, where the report's pass moves C on and keeps its
// read of A as a pass; and A off main, where GitHub decides and the review App's approval of the
// joined head moves C on and records the pass.
//
// The fault it catches is a report-decided pass taken whatever head the attester's pull request
// stands at, which passes inputs on a review of code the pull request no longer holds.
func TestAStaleReportOfAnAttesterOfWorkOnMainJoinsItAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		onMain bool
		head   string
	}{
		{name: "c's pull request left its joined head", onMain: true, head: headTwo},
		{name: "control: c's pull request at its joined head", onMain: true},
		{name: "control: a off main, github's approval of the joined head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := attesterReport{verdict: "pass", read: []string{"a"}, head: tc.head}
			if tc.onMain {
				r.onMain = []string{"a"}
			}
			f, pr := attesterReported(t, r, "a")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			apply := applyFactsRaw(t, f.pool, f.engine)
			if tc.onMain {
				mustTake(t, "a maintainer's comment", apply("note", aNoteOn(pr)))
			} else {
				mustTake(t, "C's reviewer's own approval of its joined head", apply("approval",
					joinWaitReviewersOwn(t, f.pool, f.engine, f.issue.Key, "c", pr, 1, "approved", headOne)))
			}
			c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]
			passes := attestationsOf(t, f, "a", "c", "pass")
			if tc.head == "" {
				if c.Place == before.Place && c.State == before.State && c.StepWait == before.StepWait || passes != 1 {
					t.Fatalf("C after the fact = state %s, place %+v, wait %q, with %d passes of A; want it moved on with one pass of A",
						c.State, c.Place, c.StepWait, passes)
				}
				return
			}
			if passes != 0 || c.Place != before.Place || c.StepWait != record.StepWaitJoin || c.JoinAttempt <= before.JoinAttempt {
				t.Fatalf("with C's pull request off its joined head, C after the comment = place %+v (was %+v), wait %q, attempt %d (was %d), "+
					"with %d passes of A; want it in a new join at its place and no pass: the report decided only for the head its review read",
					c.Place, before.Place, c.StepWait, c.JoinAttempt, before.JoinAttempt, passes)
			}
		})
	}
}
