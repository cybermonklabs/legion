package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A tester's report of a join that names no commit is of the head its run started at
// (joinedStep.head). The plugin sends such a report wherever the tester's handoff record names no
// readable head (pi-shared's handoff-record.ts), and the route takes a tester's completion with no
// commit (api's handoff.go requires one of the implementer, the merger and the deployment's roles
// alone). So once a push moved the pull request's head, the first such report, from the run the
// move into the join started at the implementer's head, is stale, and the tester runs again on the
// new head; the next such report, from that run, is of the new head, so the join moves on it: on to
// the owner's acceptance on a pass, and back once to the implementer on a fail. The tester starts
// no third time. Its control is told read from the step the work came from alone (workFrom), under
// which every such report is of the implementer's head and the tester starts again on each.
func TestAJoinedReportWithNoCommitIsOfTheHeadItsRunStartedAt(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			pool, engine, root := joinRoot(t)
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			first := roleRowOf(t, pool, engine, root.Key, claim.RoleTester).Entry
			seedPR(t, pool, joinPullRequest(root.Key, headTwo))
			testerReports(t, pool, engine, root.Key, "pass", "", "test-1", 0)
			reviewerDecides(t, pool, engine, "approved", headTwo, "ship it")

			starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
			if entry := roleRowOf(t, pool, engine, root.Key, claim.RoleTester).Entry; entry != first+1 || len(starts) == 0 ||
				!strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
				t.Fatalf("after a report with no commit of the run told %s, the tester's entry is %d and its starts %+v; want entry %d, a second run, started on %s",
					headOne, entry, starts, first+1, headTwo)
			}

			testerReports(t, pool, engine, root.Key, verdict, "", "test-2", 0)

			if entry := roleRowOf(t, pool, engine, root.Key, claim.RoleTester).Entry; entry != first+1 {
				t.Fatalf("after a report with no commit of the run on %s, the tester's entry is %d, want %d: the report is of the head that run started at, so no third run starts",
					headTwo, entry, first+1)
			}
			if verdict == "pass" {
				assertAcceptingOn(t, pool, engine, root.Key, headTwo)
				return
			}
			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Implementing {
				t.Fatalf("%s after the fail of the run on %s stands in %s, want implementing", root.Key, headTwo, got.Phase)
			}
			if got := taskOf(t, pool, engine, root.Key).Counts; got.Pass != 1 || got.Rounds != 0 {
				t.Fatalf("the counts after the fail = %+v, want one return and no review round", got)
			}
		})
	}
}
