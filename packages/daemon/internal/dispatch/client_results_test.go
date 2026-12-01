package dispatch

//ci:reads packages/contracts/fixtures/dispatch-results/* TestIssueResultsReadsEachCheckState and TestGetIssueKeepsEachChild read Dispatch's captured answers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// resultsFixtureDir is where Dispatch's captured answers live, from this package.
var resultsFixtureDir = filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-results")

// resultsFixture is one of Dispatch's captured answers in packages/contracts/fixtures/dispatch-results
// (its results read, or the issue read of issue-with-a-backlog-child), as Dispatch's own
// TestTheResultsReadOfEachCodeState and TestTheResultsReadOfEachLiveState wrote it.
func resultsFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(resultsFixtureDir, name+".json"))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return body
}

// The read of an issue's checks decodes each of Dispatch's own answers through the method its
// request names: the read with no query through IssueResults, and the read at one commit
// (?at=<commit>) through IssueResultsAt, whose request names that commit. Each answer decodes
// whole, every check of it: its document, what it is compared with (the named commit, a pull
// request's head, a branch with the merge of the work on it, a linked repository's branch) and why
// nothing is, its answer and reason, the results that decide it and their commit, each subject's
// state, and the current deploy of a live check. Every fixture of the directory is one of these
// reads but issue-with-a-backlog-child, an issue read TestGetIssueKeepsEachChild decodes. An
// answer for another issue than the one read is refused.
func TestIssueResultsReadsEachCheckState(t *testing.T) {
	const (
		// document is the fixtures' placeholder of the Verification document's id, and first and
		// second those of the results' ids, by order of first appearance.
		document = "00000000-0000-4000-8000-000000000001"
		first    = "00000000-0000-4000-8000-000000000002"
		second   = "00000000-0000-4000-8000-000000000003"
		merge    = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
		c0       = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
		c1       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		c2       = "2222222222222222222222222222222222222222"
		// mergedHead is the final head of #101, which merged, and openHead the head of #102, open.
		mergedHead = "1111111111111111111111111111111111111111"
		openHead   = "2222222222222222222222222222222222222222"
		// linkedMerge is the merge of #9 of acme/tools, a repository the issue links.
		linkedMerge = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		// m1 is #70's merge into the integration branch legion/ACME-0, m2 the merge of #5 that
		// lands that branch on main, and onMain a commit of main after it.
		m1     = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
		m2     = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		onMain = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	)
	mainAtMerge := []CheckBasis{{Kind: CheckBasisBranch, Branch: "main", MergeCommit: merge}}
	linkedBranches := []CheckBasis{{Kind: CheckBasisBranch, Branch: "main"}, {Kind: CheckBasisBranch, Repo: "acme/tools", Branch: "main", MergeCommit: linkedMerge}}
	pullRequest := func(number int) *int { return &number }
	heads := []CheckBasis{
		{Kind: CheckBasisPullRequest, Commit: openHead, PullRequest: pullRequest(102)},
		{Kind: CheckBasisPullRequest, Commit: mergedHead, PullRequest: pullRequest(101), Merged: true},
	}
	openSubjectNoResult := []PassStandsSubject{{Basis: heads[0], Answer: PassStandsNo, Reason: PassStandsReasonNoResult}}
	atMergedHead := []CheckBasis{{Kind: CheckBasisNamed, Commit: mergedHead}}
	// The fixture's placeholder of the deploy's time: the second time of its answer, after the result.
	deployed := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	cases := []struct {
		fixture string
		// at is the commit the read names, "" for the read with no query.
		at     string
		checks []CheckBlock
	}{
		{fixture: "code-pass", checks: []CheckBlock{{BlockID: "k5", When: CheckAfterMerge, ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsYes, Results: []string{first}, Commit: c1}}}},
		{fixture: "code-fail", checks: []CheckBlock{{BlockID: "k5", When: CheckAfterMerge, ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonFail, Results: []string{first}, Commit: c1}}}},
		{fixture: "code-pass-then-newer-fail", checks: []CheckBlock{{BlockID: "k5", When: CheckAfterMerge, ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonFail, Results: []string{first}, Commit: c2}}}},
		{fixture: "code-pass-and-fail", checks: []CheckBlock{{BlockID: "k5", When: CheckAfterMerge, ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonPassAndFail, Results: []string{first, second}, Commit: c1}}}},
		{fixture: "code-no-result", checks: []CheckBlock{{BlockID: "k5", When: CheckAfterMerge, ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}}}},
		{fixture: "code-no-merge", checks: []CheckBlock{{BlockID: "k5", When: CheckAfterMerge, ComparedWith: []CheckBasis{}, ComparedNothing: "not_merged",
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}}}},
		{fixture: "code-linked-merge-only", checks: []CheckBlock{
			{BlockID: "k4", When: CheckAfterMerge, ComparedWith: linkedBranches,
				PassStands: PassStands{Answer: PassStandsYes, Results: []string{first}, Commit: linkedMerge}},
			{BlockID: "k5", When: CheckDefaultBranch, ComparedWith: linkedBranches,
				PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}},
		}},
		{fixture: "default-branch-merged-elsewhere-landed", checks: []CheckBlock{
			{BlockID: "k5", When: CheckAfterMerge, ComparedWith: []CheckBasis{
				{Kind: CheckBasisBranch, Branch: "legion/ACME-0", MergeCommit: m1}, {Kind: CheckBasisBranch, Branch: "main", MergeCommit: m2}},
				PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}},
			{BlockID: "k6", When: CheckDefaultBranch, ComparedWith: []CheckBasis{{Kind: CheckBasisBranch, Branch: "main", MergeCommit: m2}},
				PassStands: PassStands{Answer: PassStandsYes, Results: []string{first}, Commit: onMain}},
		}},
		{fixture: "default-branch-merged-elsewhere-not-landed", checks: []CheckBlock{
			{BlockID: "k5", When: CheckAfterMerge, ComparedWith: []CheckBasis{{Kind: CheckBasisBranch, Branch: "legion/ACME-0", MergeCommit: m1}},
				PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}},
			{BlockID: "k6", When: CheckDefaultBranch, ComparedWith: []CheckBasis{{Kind: CheckBasisBranch, Branch: "main"}},
				PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}},
		}},
		{fixture: "before-merge-second-pull-request-open", checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: heads,
			PassStands: PassStands{Answer: PassStandsNo, Subjects: openSubjectNoResult}}}},
		{fixture: "before-merge-fail-second-pull-request-open", checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: heads,
			PassStands: PassStands{Answer: PassStandsNo, Subjects: openSubjectNoResult}}}},
		{fixture: "before-merge-no-result-second-pull-request-open", checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: heads,
			PassStands: PassStands{Answer: PassStandsNo, Subjects: openSubjectNoResult}}}},
		{fixture: "before-merge-at-first-head", at: mergedHead, checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: atMergedHead,
			PassStands: PassStands{Answer: PassStandsYes, Results: []string{first}, Commit: mergedHead}}}},
		{fixture: "before-merge-fail-at-first-head", at: mergedHead, checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: atMergedHead,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonFail, Results: []string{first}, Commit: mergedHead}}}},
		{fixture: "before-merge-no-result-at-first-head", at: mergedHead, checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: atMergedHead,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}}}},
		{fixture: "live-no-deploy", checks: []CheckBlock{{BlockID: "live", When: CheckAfterMerge, Subject: CheckSubjectProduction, Program: "renderer", ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonNoDeploy}}}},
		{fixture: "live-no-result-from-deploy", checks: []CheckBlock{{BlockID: "live", When: CheckAfterMerge, Subject: CheckSubjectProduction, Program: "renderer", ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonNoResultFromDeploy, Deploy: &CheckDeploy{Program: "renderer", Commit: c1, DeployedAt: deployed}}}}},
		{fixture: "live-program-not-named", checks: []CheckBlock{{BlockID: "live", When: CheckAfterMerge, Subject: CheckSubjectProduction, ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonProgramNotNamed}}}},
		{fixture: "live-deploy-not-merged", checks: []CheckBlock{{BlockID: "live", When: CheckAfterMerge, Subject: CheckSubjectProduction, Program: "renderer", ComparedWith: mainAtMerge,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonDeployNotMerged, Deploy: &CheckDeploy{Program: "renderer", Commit: c0, DeployedAt: deployed}}}}},
	}
	// read serves body, one of Dispatch's answers, to one read of ACME-1's checks through
	// IssueResults or, where at names a commit, IssueResultsAt, and answers what the client
	// decoded and the one request it sent.
	read := func(t *testing.T, body []byte, key, at string) (IssueResults, string, error) {
		t.Helper()
		var asked []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assertBearer(t, r)
			asked = append(asked, r.Method+" "+r.URL.RequestURI())
			_, _ = w.Write(body)
		}))
		defer server.Close()
		client := New(server.URL, BearerTransport(dispatchToken, nil))
		var decoded IssueResults
		var err error
		if at == "" {
			decoded, err = client.IssueResults(context.Background(), key)
		} else {
			decoded, err = client.IssueResultsAt(context.Background(), key, at)
		}
		if len(asked) != 1 {
			t.Fatalf("the read sent %q, want one request", asked)
		}
		return decoded, asked[0], err
	}
	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			got, asked, err := read(t, resultsFixture(t, tc.fixture), "ACME-1", tc.at)
			if err != nil {
				t.Fatalf("read the results at %q: %v", tc.at, err)
			}
			request := "GET /api/v1/issues/ACME-1/results"
			if tc.at != "" {
				request += "?at=" + tc.at
			}
			if asked != request {
				t.Fatalf("asked %q, want %q", asked, request)
			}
			// Every check of every fixture is of the issue's one Verification document.
			checks := slices.Clone(tc.checks)
			for index := range checks {
				checks[index].ArtifactID = document
			}
			if want := (IssueResults{Issue: "ACME-1", VerificationArtifactID: document, Checks: checks}); !reflect.DeepEqual(got, want) {
				t.Fatalf("the read decoded %+v, want %+v", got, want)
			}
		})
	}
	t.Run("every fixture is read", func(t *testing.T) {
		files, err := filepath.Glob(filepath.Join(resultsFixtureDir, "*.json"))
		if err != nil || len(files) == 0 {
			t.Fatalf("list the fixtures of %s: %v (%d files)", resultsFixtureDir, err, len(files))
		}
		read := map[string]bool{"issue-with-a-backlog-child": true}
		for _, tc := range cases {
			read[tc.fixture] = true
		}
		for _, file := range files {
			if name := strings.TrimSuffix(filepath.Base(file), ".json"); !read[name] {
				t.Errorf("the fixture %s is read by no case of this test", name)
			}
		}
	})
	t.Run("an answer for another issue", func(t *testing.T) {
		body := resultsFixture(t, "code-pass")
		for _, at := range []string{"", c1} {
			got, _, err := read(t, body, "ACME-2", at)
			if want := `read the results of ACME-2: Dispatch answered the results of "ACME-1"`; err == nil || err.Error() != want {
				t.Fatalf("a read of ACME-2 at %q answered ACME-1's results: error %v, want %q", at, err, want)
			}
			if !reflect.DeepEqual(got, IssueResults{}) {
				t.Fatalf("a read of ACME-2 at %q refused ACME-1's answer yet gave %+v", at, got)
			}
		}
	})
}

// The issue read keeps each child Dispatch lists, by key and status, as Dispatch's own answer of
// an issue with one child in backlog holds it.
func TestGetIssueKeepsEachChild(t *testing.T) {
	body := resultsFixture(t, "issue-with-a-backlog-child")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/ACME-1" {
			t.Fatalf("request = %s %s, want GET /api/v1/issues/ACME-1", r.Method, r.URL.Path)
		}
		_, _ = w.Write(body)
	}))
	defer server.Close()
	issue, err := New(server.URL, BearerTransport(dispatchToken, nil)).GetIssue(context.Background(), "ACME-1")
	if err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	if want := []IssueChild{{Key: "ACME-2", Status: "backlog"}}; !reflect.DeepEqual(issue.Children, want) {
		t.Fatalf("the children = %+v, want %+v", issue.Children, want)
	}
}

// The issue read keeps each external link Dispatch lists, by URL and kind, in Dispatch's order,
// and a link Dispatch names no kind of keeps none.
func TestGetIssueKeepsItsLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/ACME-1" {
			t.Fatalf("request = %s %s, want GET /api/v1/issues/ACME-1", r.Method, r.URL.Path)
		}
		writeJSON(t, w, map[string]any{"key": "ACME-1", "external_links": []map[string]any{{"url": "https://github.com/acme/widgets/pull/70", "kind": "github_pr"}, {"url": "https://tracker.example/ACME-1"}}})
	}))
	defer server.Close()
	issue, err := New(server.URL, BearerTransport(dispatchToken, nil)).GetIssue(context.Background(), "ACME-1")
	if err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	want := []IssueLink{{URL: "https://github.com/acme/widgets/pull/70", Kind: "github_pr"}, {URL: "https://tracker.example/ACME-1"}}
	if !reflect.DeepEqual(issue.Links, want) {
		t.Fatalf("the links = %+v, want %+v", issue.Links, want)
	}
}
