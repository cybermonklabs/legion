package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A step of a join sends the work back with its own report, never with a move: the task returns
// once, after each step of the join reported, to the earliest step the reports name (R25 of
// dispatch://INFRA-3570/spec), and a move back from the tester or the reviewer while the join runs
// would return it before the other step reported. So the move is refused BACKWARD_REFUSED
// (backwardRefusal), whichever step of either order sends it and whichever earlier step it names,
// by its phase or by its place (returnTo): the task stays at the join with both steps running,
// counts no pass and starts no earlier step.
// The reports the refusal names then return the task once, to the step the move named: the
// tester's fail with returnTo and the reviewer's request for changes. Its control is
// backwardRefusal without its case for a step of a join, under which the move is taken at once.
func TestAStepOfAJoinSendsTheWorkBackWithItsReportAlone(t *testing.T) {
	t.Parallel()
	for _, reviewerFirst := range []bool{false, true} {
		for _, requester := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
			for _, back := range []struct {
				to       phase.Phase
				returnTo int
			}{{phase.Planning, 0}, {phase.Implementing, 0}, {phase.Planning, 1}} {
				to := back.to
				t.Run(fmt.Sprintf("reviewer-first=%t/%s/to-%s/return-to-%d", reviewerFirst, requester, to, back.returnTo), func(t *testing.T) {
					pool, engine, root := joinRootInOrder(t, reviewerFirst)
					at, steps := phase.Testing, "steps 3 (tester) and 4 (reviewer)"
					if reviewerFirst {
						at, steps = phase.Reviewing, "steps 3 (reviewer) and 4 (tester)"
					}
					implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
					role := claim.RoleImplementer
					if to == phase.Planning {
						role = claim.RolePlanner
					}
					before := len(roleStartsOf(t, pool, root.Key, role))

					result := applyFacts(t, pool, engine)(string(requester)+"-back", intake.BackwardMove{Issue: root.Key, Requester: requester, To: to,
						ReturnTo: back.returnTo, Reason: "the plan misses a case"})

					if refusalCode(result) != "BACKWARD_REFUSED" {
						t.Fatalf("the %s's move to %s at the join = %+v, want BACKWARD_REFUSED: no return before each step of the join reported", requester, to, result)
					}
					for _, want := range []string{steps + ", which run together", "returnTo", fmt.Sprintf("The %s's move to %s changed nothing.", requester, to)} {
						if !strings.Contains(result.Refusal.Message, want) {
							t.Fatalf("the refusal says %q, want it to say %q", result.Refusal.Message, want)
						}
					}
					if got := issueOf(t, pool, engine, root.Key); got.Phase != at {
						t.Fatalf("%s after the refused move stands in %s, want %s, the join's phase", root.Key, got.Phase, at)
					}
					wantRunning := []claim.Role{claim.RoleTester, claim.RoleReviewer}
					if reviewerFirst {
						slices.Reverse(wantRunning)
					}
					if got := runningRoles(t, pool, engine, root.Key, at); !slices.Equal(got, wantRunning) {
						t.Fatalf("the running steps after the refused move = %v, want %v, both steps of the join", got, wantRunning)
					}
					if got := taskOf(t, pool, engine, root.Key); got.Counts.Pass != 0 || len(got.JoinReported) != 0 || got.JoinReturnTo != 0 {
						t.Fatalf("the task after the refused move = %+v, want no return and no report taken", got)
					}
					if starts := roleStartsOf(t, pool, root.Key, role); len(starts) != before {
						t.Fatalf("the %s's starts after the refused move = %+v, want the %d before it", role, starts, before)
					}

					returnTo := 0
					if to == phase.Planning {
						returnTo = 1
					}
					testerReports(t, pool, engine, root.Key, "fail", headOne, "test-1", returnTo)
					reviewerDecides(t, pool, engine, "changes_requested", headOne, "The plan misses a case.")

					if got := issueOf(t, pool, engine, root.Key); got.Phase != to {
						t.Fatalf("%s after both reports stands in %s, want %s", root.Key, got.Phase, to)
					}
					if got := taskOf(t, pool, engine, root.Key).Counts; got.Pass != 1 {
						t.Fatalf("the counts after both reports = %+v, want one return", got)
					}
					if starts := roleStartsOf(t, pool, root.Key, role); len(starts) != before+1 {
						t.Fatalf("the %s's starts after both reports = %+v, want one more than the %d before the join, its one return", role, starts, before)
					}
				})
			}
		}
	}
}
