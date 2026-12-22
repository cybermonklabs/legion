package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A report without a commit must follow its own run, not the earlier handoff's head.
func TestAJoinedReportWithNoCommitIsOfTheHeadItsRunStartedAt(t *testing.T) {
	t.Parallel()
	for _, verdict := range []string{"pass", "fail"} {
		t.Run(verdict, func(t *testing.T) {
			pool, engine, root := joinRoot(t)
			implementerPasses(t, pool, engine, root.Key, headOne, "implement-1")
			first := entryOf(t, pool, root.Key, claim.RoleTester).Entry.Entry
			seedPR(t, pool, joinPullRequest(root.Key, headTwo))
			testerReports(t, pool, engine, root.Key, "pass", "", "test-1", 0)
			reviewerDecides(t, pool, engine, "approved", headTwo, "ship it")

			starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
			if entry := entryOf(t, pool, root.Key, claim.RoleTester).Entry.Entry; entry != first+1 || len(starts) == 0 ||
				!strings.Contains(starts[len(starts)-1].Task, "runs again on "+headTwo) {
				t.Fatalf("after a report with no commit of the run told %s, the tester's entry is %d and its starts %+v; want entry %d, a second run, started on %s",
					headOne, entry, starts, first+1, headTwo)
			}

			testerReports(t, pool, engine, root.Key, verdict, "", "test-2", 0)

			if entry := entryOf(t, pool, root.Key, claim.RoleTester).Entry.Entry; entry != first+1 {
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
			if got := taskOf(t, pool, engine, root.Key).Counts; got.Pass != 1 {
				t.Fatalf("the counts after the fail = %+v, want one return", got)
			}
		})
	}
}
