package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A and implements nothing, joined at headOne, its pull request at headOne; D needs C and
// merges, so C's pass moves C to done. C passed before at headOne, and the base holds that head:
// C's own work is on main, so the report alone decides its review step (githubDecides), though A
// is still off main. C's reviewer completed with its verdict pass, naming headTwo, its row holding
// the review App's approval of headOne. A maintainer's comment settles the round: the report passes
// C at headTwo, the head it names, and the move writes headTwo as C's passed head, which the base
// does not hold. The admission binding the pass writes is of the report the settlement took, at
// headTwo: the move carries the settlement's reading (reportedMove) and does not ask again, after
// its own writes, who decides (asked again, C's new passed head is off main and A is off main, so
// GitHub's approval of headOne would bind). The control keeps C's work off main: GitHub decides,
// and the reviewer's own approval of headOne passes C and binds headOne.
//
// The fault it catches is a move that reads who decides again after writing the passed head, and
// binds GitHub's head for a pass the report decided.
func TestAMoveTheReportDecidedBindsItsHeadAfterItsOwnWrites(t *testing.T) {
	t.Parallel()
	for _, ownOnBase := range []bool{true, false} {
		name := "c's passed head on the base, a off main"
		if !ownOnBase {
			name = "control: c off main"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, pr := attesterReported(t, attesterReport{verdict: "pass", read: []string{"a"}, commit: headTwo, downstream: true,
				decision: &record.ReviewDecision{State: "approved", Head: headOne, Body: "ship it"}}, "a")
			apply := applyFactsRaw(t, f.pool, f.engine)
			want := headOne
			if ownOnBase {
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					return f.engine.store.SetPassedHead(t.Context(), tx, f.issue.Key, 1, "c", headOne)
				})
				seedPassedHeadOnBase(t, f, "c", headOne)
				mustTake(t, "a maintainer's comment", apply("note", aNoteOn(pr)))
				want = headTwo
			} else {
				mustTake(t, "C's reviewer's own approval of headOne", apply("approval",
					joinWaitReviewersOwn(t, f.pool, f.engine, f.issue.Key, "c", pr, 1, "approved", headOne)))
			}
			if c := tasksOf(t, f.pool, f.engine, f.issue.Key)["c"]; c.State != record.TaskPassed {
				t.Fatalf("setup: C after the fact = state %s, place %+v, wait %q; want its review step passed", c.State, c.Place, c.StepWait)
			}
			binding := issueOf(t, f.pool, f.engine, f.issue.Key).LiveSlotBinding()
			if binding == nil || binding.Head != want {
				t.Fatalf("the admission binding = %+v, want one at %s: the head of the review the settlement took", binding, want)
			}
		})
	}
}
