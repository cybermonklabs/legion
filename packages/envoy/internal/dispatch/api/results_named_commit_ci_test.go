// results_named_commit_ci_test.go holds GET /api/v1/issues/{key}/results?at=<commit> for a check
// CI proves: the read reads the check runs at the named commit, in the repository the issue
// resolves to, and answers the check there as a head at that commit answers it: the runs of heads
// at other commits do not decide it, though a run at the same commit in another repository counts
// there as at any head. The test reads the route's answer into the package's own types, so it
// builds at a commit before the rule and fails there on its own assertions.
package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The commits of this test: A, the final head of #70, which merged; B, the head of #71, which is
// open; and C, a commit no pull request heads, with no run GitHub lists.
const (
	namedCIMergedHead = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
	namedCIOpenHead   = "b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7"
	namedCIBareCommit = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
)

// TestACheckCIProvesReadAtANamedCommitAnswersFromTheRunsThere: a merged head A whose CI passed,
// beside an open pull request at B. A read at A reads the runs at A, in the issue's repository, and
// answers yes from A's run with A's derived result, whether B's runs could not be read or B's run
// failed: B's state never reaches A's. A fail at A is no/fail with A's result, a read at a commit
// whose runs GitHub could not be read is unknown/read_failed while B passes, and a read at B reads
// B once. The check's `ci` is the read at the named commit.
func TestACheckCIProvesReadAtANamedCommitAnswersFromTheRunsThere(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "RESNA", "acme/widgets", "A check CI proves read at a merged head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	writeHead(t, database, "acme/widgets", 70, namedCIMergedHead, "merged", issue.Key)
	writeHead(t, database, "acme/widgets", 71, namedCIOpenHead, "open", issue.Key)
	github.set("acme/widgets", namedCIMergedHead, completedRun(61, "go-checks", "success"))

	// atMerged reads c1 at A and fails the test unless it answers yes from A's run alone, A's `ci`
	// naming that run, and the read asked GitHub for A's runs once.
	atMerged := func(t *testing.T, what string) {
		t.Helper()
		before := github.requests("acme/widgets", namedCIMergedHead)
		c1 := checkOf(t, readResultsAt(t, handler, issue.Key, namedCIMergedHead), "c1")
		stands := c1.PassStands
		if stands.Answer != model.PassStandsYes || stands.Reason != "" || !slices.Equal(stands.Roles, []string{"ci"}) ||
			!slices.Equal(stands.Results, []string{"ci-run:61"}) || stands.Commit != namedCIMergedHead {
			t.Fatalf("%s: c1 at A reads %+v, want yes from ci with ci-run:61 at %s", what, stands, namedCIMergedHead)
		}
		if c1.CI == nil || c1.CI.State != model.CIStatePass || c1.CI.Commit != namedCIMergedHead || c1.CI.Repo != "acme/widgets" || c1.CI.Result != "ci-run:61" {
			t.Fatalf("%s: c1's ci at A is %+v, want the pass of ci-run:61 read at %s in acme/widgets", what, c1.CI, namedCIMergedHead)
		}
		if asked := github.requests("acme/widgets", namedCIMergedHead) - before; asked != 1 {
			t.Fatalf("%s: the read at A asked GitHub for A's runs %d times, want once", what, asked)
		}
	}

	// B's runs cannot be read: GitHub answers 422 for a commit it lists no runs of.
	ciEachHeadWants(t, "B unread, read with no commit", ciEachHeadRead(t, handler, issue.Key), namedCIOpenHead, "unknown", "read_failed")
	if asked := github.requests("acme/widgets", namedCIMergedHead); asked != 0 {
		t.Fatalf("a read naming no commit asked GitHub for A's runs %d times, want none: A is no head it selects", asked)
	}
	atMerged(t, "B unread")

	github.set("acme/widgets", namedCIOpenHead, completedRun(62, "go-checks", "failure"))
	ciEachHeadWants(t, "B failed, read with no commit", ciEachHeadRead(t, handler, issue.Key), namedCIOpenHead, "no", "fail")
	atMerged(t, "B failed")

	t.Run("a fail at the named commit", func(t *testing.T) {
		github.set("acme/widgets", namedCIMergedHead, completedRun(63, "go-checks", "failure"))
		t.Cleanup(func() { github.set("acme/widgets", namedCIMergedHead, completedRun(61, "go-checks", "success")) })
		stands := checkOf(t, readResultsAt(t, handler, issue.Key, namedCIMergedHead), "c1").PassStands
		if stands.Answer != model.PassStandsNo || stands.Reason != model.PassStandsReasonFail ||
			!slices.Equal(stands.Results, []string{"ci-run:63"}) || stands.Commit != namedCIMergedHead {
			t.Fatalf("c1 at A, whose run failed, reads %+v, want no/fail with ci-run:63 at %s", stands, namedCIMergedHead)
		}
	})

	t.Run("a named commit whose runs cannot be read", func(t *testing.T) {
		github.set("acme/widgets", namedCIOpenHead, completedRun(64, "go-checks", "success"))
		ciEachHeadWants(t, "B passed, read with no commit", ciEachHeadRead(t, handler, issue.Key), namedCIOpenHead, "yes", "")
		c1 := checkOf(t, readResultsAt(t, handler, issue.Key, namedCIBareCommit), "c1")
		if stands := c1.PassStands; stands.Answer != model.PassStandsUnknown || stands.Reason != model.PassStandsReasonReadFailed || len(stands.Results) != 0 {
			t.Fatalf("c1 at C, whose runs GitHub could not be read, reads %+v beside B's pass, want unknown/read_failed", stands)
		}
		if c1.CI == nil || c1.CI.State != model.CIStateUnread || c1.CI.Case != ciCaseUnreadable || c1.CI.Commit != namedCIBareCommit {
			t.Fatalf("c1's ci at C is %+v, want the unread read at %s", c1.CI, namedCIBareCommit)
		}
	})

	t.Run("a named commit that is a head the read selects", func(t *testing.T) {
		github.set("acme/widgets", namedCIOpenHead, completedRun(64, "go-checks", "success"))
		before := github.requests("acme/widgets", namedCIOpenHead)
		stands := checkOf(t, readResultsAt(t, handler, issue.Key, namedCIOpenHead), "c1").PassStands
		if stands.Answer != model.PassStandsYes || !slices.Equal(stands.Results, []string{"ci-run:64"}) || stands.Commit != namedCIOpenHead {
			t.Fatalf("c1 at B reads %+v, want yes with ci-run:64 at %s", stands, namedCIOpenHead)
		}
		if asked := github.requests("acme/widgets", namedCIOpenHead) - before; asked != 1 {
			t.Fatalf("the read at B, a head it selects, asked GitHub for B's runs %d times, want once", asked)
		}
	})
}
