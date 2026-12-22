// results_named_commit_ci_test.go holds GET /api/v1/issues/{key}/results?at=<commit> for a check
// CI proves: a named commit that is the head of a merged or an open pull request of the issue is
// read, in each repository whose pull request it heads, and the check answers from the runs there;
// a named commit that heads no pull request is read at no head and answers not_derived_at. The
// tests read the route's answer into the package's own types, so they build at a commit before the
// rule and fail there on their own assertions.
package api

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The commits of this test: A, the final head of #70, which merged; B, the head of #71, which is
// open; and C, a commit no pull request of the issue heads.
const (
	namedCIMergedHead = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
	namedCIOpenHead   = "b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7"
	namedCIBareCommit = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
)

// TestACheckCIProvesReadAtANamedCommitAnswersFromTheRunsThere: a merged head A whose CI passed,
// beside an open pull request at B. A read at A, the final head of a merged pull request, reads
// the runs at A though no read naming no commit selects it (issueCIHeads), and answers yes from A's
// run with A's derived result, whether B's runs could not be read or B's run failed: B's state
// never reaches A's. A fail at A is no/fail with A's result. A read at C, a commit that heads no
// pull request of the issue, answers not_derived_at and reads no run there, and a read at B, an
// open head, reads B once. The check's `ci` is the read at the named commit's head.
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
		testcleanup.Add(t, func() { github.set("acme/widgets", namedCIMergedHead, completedRun(61, "go-checks", "success")) })
		stands := checkOf(t, readResultsAt(t, handler, issue.Key, namedCIMergedHead), "c1").PassStands
		if stands.Answer != model.PassStandsNo || stands.Reason != model.PassStandsReasonFail ||
			!slices.Equal(stands.Results, []string{"ci-run:63"}) || stands.Commit != namedCIMergedHead {
			t.Fatalf("c1 at A, whose run failed, reads %+v, want no/fail with ci-run:63 at %s", stands, namedCIMergedHead)
		}
	})

	t.Run("a named commit that heads no pull request", func(t *testing.T) {
		github.set("acme/widgets", namedCIOpenHead, completedRun(64, "go-checks", "success"))
		ciEachHeadWants(t, "B passed, read with no commit", ciEachHeadRead(t, handler, issue.Key), namedCIOpenHead, "yes", "")
		before := github.requests("acme/widgets", namedCIBareCommit)
		c1 := checkOf(t, readResultsAt(t, handler, issue.Key, namedCIBareCommit), "c1")
		if stands := c1.PassStands; stands.Answer != model.PassStandsNo || stands.Reason != model.PassStandsReasonNoResult || len(stands.Results) != 0 {
			t.Fatalf("c1 at C, a commit no pull request heads, reads %+v beside B's pass, want no/no_result", stands)
		}
		if c1.CI == nil || c1.CI.State != model.CIStateNoResult || c1.CI.Case != ciCaseNotDerivedAt || c1.CI.Commit != namedCIBareCommit {
			t.Fatalf("c1's ci at C is %+v, want not_derived_at at %s", c1.CI, namedCIBareCommit)
		}
		if asked := github.requests("acme/widgets", namedCIBareCommit) - before; asked != 0 {
			t.Fatalf("the read at C asked GitHub for its runs %d times, want none: Dispatch reads no run at a commit that heads no pull request", asked)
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

// namedCISharedHead is S, a commit acme/widgets and acme/infra both hold, as two repositories that
// share history do.
const namedCISharedHead = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"

// TestEachRepositoryWhosePullRequestHeadsANamedCommitIsReadThere: R8 at a named commit. S heads #70
// of acme/widgets, whose go-checks passed there, and #9 of acme/infra, which merged. A read at S
// reads S's runs once in each repository. Where acme/infra's go-checks failed there, the fail
// derives a result beside the pass and the commit holds both (R4): c1 at S is unknown for
// pass_and_fail, naming the two, never yes from acme/widgets' pass alone. It holds where #70 is
// open, a head every read selects, and where #70 merged too beside #71, open at B, so that neither
// head at S is one a read naming no commit selects. Where GitHub could not be read for acme/infra's
// runs at S, c1 at S is unknown for read_failed and names no result, though acme/widgets' pass is
// its `ci`: #70 is open, so acme/widgets' head comes first, and a read that took the verdict from
// `ci` alone would answer yes.
func TestEachRepositoryWhosePullRequestHeadsANamedCommitIsReadThere(t *testing.T) {
	t.Parallel()
	passAndFail := displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonPassAndFail,
		Results: []string{"ci-run:81", "ci-run:82"}, Commit: namedCISharedHead}
	// infra is the conclusion of acme/infra's go-checks at S, and "" where GitHub lists no runs
	// there, so the read of them fails (ciEachHeadGitHub.set).
	for _, each := range []struct {
		name, project, widgets, infra string
		verdicts                      map[string]string
		want                          displaymodel.CheckPassStands
	}{
		{name: "an open head beside a merged one", project: "RESNB", widgets: "open", infra: "failure",
			verdicts: map[string]string{"ci-run:81": "pass", "ci-run:82": "fail"}, want: passAndFail},
		{name: "two merged heads beside an open one at another commit", project: "RESNC", widgets: "merged", infra: "failure",
			verdicts: map[string]string{"ci-run:81": "pass", "ci-run:82": "fail"}, want: passAndFail},
		{name: "a pass beside a read GitHub refused", project: "RESNE", widgets: "open",
			verdicts: map[string]string{"ci-run:81": "pass"},
			want:     displaymodel.CheckPassStands{Answer: model.PassStandsUnknown, Reason: model.PassStandsReasonReadFailed}},
	} {
		t.Run(each.name, func(t *testing.T) {
			t.Parallel()
			github := newCIEachHeadGitHub()
			handler, database, _ := resultsGitHubServed(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
			issue := issueInRepository(t, handler, each.project, "acme/widgets", "A named commit two repositories head")
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
			writeHead(t, database, "acme/widgets", 70, namedCISharedHead, each.widgets, issue.Key)
			writeHead(t, database, "acme/infra", 9, namedCISharedHead, "merged", issue.Key)
			if each.widgets == "merged" {
				writeHead(t, database, "acme/widgets", 71, namedCIOpenHead, "open", issue.Key)
				github.set("acme/widgets", namedCIOpenHead, completedRun(83, "go-checks", "success"))
			}
			github.set("acme/widgets", namedCISharedHead, completedRun(81, "go-checks", "success"))
			if each.infra != "" {
				github.set("acme/infra", namedCISharedHead, completedRun(82, "go-checks", each.infra))
			}

			c1 := checkOf(t, readResultsAt(t, handler, issue.Key, namedCISharedHead), "c1")
			if widgets, infra := github.requests("acme/widgets", namedCISharedHead), github.requests("acme/infra", namedCISharedHead); widgets != 1 || infra != 1 {
				t.Fatalf("the read at S asked GitHub for S's runs %d times in acme/widgets and %d in acme/infra, want once in each", widgets, infra)
			}
			// With #70 open, acme/widgets' head is the first at S, so c1's `ci` is its pass
			// whatever acme/infra read there.
			if ci := c1.CI; each.widgets == "open" && (ci == nil || ci.State != model.CIStatePass || ci.Repo != "acme/widgets" || ci.Result != "ci-run:81") {
				t.Fatalf("c1's ci at S is %+v, want the pass of ci-run:81 read in acme/widgets, the first head at S", ci)
			}
			verdicts := map[string]string{}
			for _, result := range c1.Results {
				if result.CommitSHA == namedCISharedHead {
					verdicts[result.ID] = result.Verdict
				}
			}
			if !maps.Equal(verdicts, each.verdicts) {
				t.Fatalf("c1 holds the results %v at S, want %v", verdicts, each.verdicts)
			}
			if stands := c1.PassStands; stands.Answer != each.want.Answer || stands.Reason != each.want.Reason ||
				!slices.Equal(stands.Results, each.want.Results) || stands.Commit != each.want.Commit {
				t.Fatalf("c1 at S reads %+v, want %s for %s, naming %v at %q", stands, each.want.Answer, each.want.Reason, each.want.Results, each.want.Commit)
			}
		})
	}
}

// namedCILinkedHead is L, the final head of #9 of acme/infra, which merged.
const namedCILinkedHead = "e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7"

// TestANamedCommitOnlyALinkedMergedPullRequestHeadsIsReadThere: the issue's one pull request is #9
// of acme/infra, a repository it does not resolve to, which only its links name as its own and
// which merged at L, so Dispatch holds no pull request attributed to the issue
// (delivery.NewestPullRequestHead answers none). A read at L reads L's runs in acme/infra once and
// answers yes from that run's derived result, never no_head.
func TestANamedCommitOnlyALinkedMergedPullRequestHeadsIsReadThere(t *testing.T) {
	t.Parallel()
	github := newCIEachHeadGitHub()
	handler, database, _ := resultsGitHubServed(t, map[string]bool{"acme/widgets": true, "acme/infra": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := issueInRepository(t, handler, "RESND", "acme/widgets", "A check CI proves read at a linked merged head")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", ciEachHeadVerification)
	linkPullRequests(t, handler, issue.Key, "https://github.com/acme/infra/pull/9")
	writeHead(t, database, "acme/infra", 9, namedCILinkedHead, "merged", "")
	github.set("acme/infra", namedCILinkedHead, completedRun(84, "go-checks", "success"))

	c1 := checkOf(t, readResultsAt(t, handler, issue.Key, namedCILinkedHead), "c1")
	if c1.CI == nil || c1.CI.State != model.CIStatePass || c1.CI.Commit != namedCILinkedHead || c1.CI.Repo != "acme/infra" || c1.CI.Result != "ci-run:84" {
		t.Fatalf("c1's ci at L is %+v, want the pass of ci-run:84 read at %s in acme/infra, never no_head", c1.CI, namedCILinkedHead)
	}
	if stands := c1.PassStands; stands.Answer != model.PassStandsYes || !slices.Equal(stands.Roles, []string{"ci"}) ||
		!slices.Equal(stands.Results, []string{"ci-run:84"}) || stands.Commit != namedCILinkedHead {
		t.Fatalf("c1 at L reads %+v, want yes from ci with ci-run:84 at %s", stands, namedCILinkedHead)
	}
	if asked := github.requests("acme/infra", namedCILinkedHead); asked != 1 {
		t.Fatalf("the read at L asked GitHub for L's runs in acme/infra %d times, want once", asked)
	}
}
