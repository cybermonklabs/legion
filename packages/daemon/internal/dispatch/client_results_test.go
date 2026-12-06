package dispatch

//ci:reads packages/contracts/fixtures/dispatch-results/* TestIssueResultsReadsEachCheckState and TestIssueChildrenReadsTheChildrenAndFallsBackOnADispatchWithoutTheRead read Dispatch's captured answers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// resultsFixtureDir is where Dispatch's captured answers live, from this package.
var resultsFixtureDir = filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-results")

// resultsFixture is one of Dispatch's captured answers in packages/contracts/fixtures/dispatch-results
// (its results read, or the issue read of issue-with-a-backlog-child), as Dispatch's own
// TestTheResultsReadOfEachCodeState, TestTheResultsReadOfEachLiveState and
// TestTheResultsReadOfAPartMergedFirst wrote it.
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
// whole, every check of it: its document, the branches it names, what it is compared with (the
// named commit, a pull request's head, a branch with the merge of the work on it, a linked
// repository's branch) and why nothing is, its answer and reason, the results that decide it and
// their commit, each subject's state, and the current deploy of a live check. Every fixture of the
// directory is one of these reads but issue-with-a-backlog-child, an issue read the children
// read's test decodes. An answer for another issue than the one read is refused.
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
		// partHead is the final head of #1, a part on legion/ACME-1-p1, the branch its check names,
		// which merged before the issue's own pull request.
		partHead = "0123456789abcdef0123456789abcdef01234567"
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
	partMerged := CheckBasis{Kind: CheckBasisPullRequest, Commit: partHead, PullRequest: pullRequest(1), Merged: true}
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
		{fixture: "before-merge-part-merged-first", checks: []CheckBlock{{BlockID: "part", When: CheckBeforeMerge, Branches: []string{"legion/ACME-1-p1"},
			ComparedWith: []CheckBasis{partMerged}, PassStands: PassStands{Answer: PassStandsYes,
				Subjects: []PassStandsSubject{{Basis: partMerged, Answer: PassStandsYes, Results: []string{first}}}}}}},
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

// TestIssueChildrenReadsTheChildrenAndFallsBackOnADispatchWithoutTheRead: IssueChildren reads one
// issue's row with its children, GET /api/v2/issues/{key}?exclude=artifacts&include=children, and
// keeps each child Dispatch lists by key and status. Where Dispatch refuses that read as one it
// does not serve, it reads GET /api/v2/issues/{key}?include=children, and on the same refusal of
// that the /api/v1 detail, which lists the children unasked, logging one Warn line before each of
// those reads. A 200 answer with no `children` member is an error, never an issue with no child,
// and `"children": []` is an issue with none. A missing issue is Missing at the first read, which
// makes no other. The /api/v1 answer is Dispatch's own of an issue with one child in backlog
// (packages/contracts/fixtures/dispatch-results); the other captured bodies are
// testdata/issue-row's, and the rest are written here, since the rule reads a refusal's status and
// code alone.
func TestIssueChildrenReadsTheChildrenAndFallsBackOnADispatchWithoutTheRead(t *testing.T) {
	const fallback = "Dispatch does not serve the issue children read; reading the issue's whole detail"
	withChildren := madeRead{http.MethodGet, "/api/v2/issues/ACME-1", "exclude=artifacts&include=children"}
	detailV2 := madeRead{http.MethodGet, "/api/v2/issues/ACME-1", "include=children"}
	detailV1 := madeRead{http.MethodGet, "/api/v1/issues/ACME-1", ""}
	warned := func(refused, read string) loggedLine {
		return loggedLine{level: slog.LevelWarn, message: fallback, attrs: map[string]string{"issue": "ACME-1", "refused": refused, "read": read}}
	}
	written := func(status int, body string) issueRowAnswer {
		return issueRowAnswer{status: status, contentType: "application/json", body: body}
	}
	backlogChild := []IssueChild{{Key: "ACME-2", Status: "backlog"}}
	rowWithAChild := written(http.StatusOK, `{"key":"ACME-1","project":"ACME","title":"A parent","status":"triage","parent":null,"rank":"U",`+
		`"labels":[],"last_seq":3,"resolved_repo":"acme/widgets","blocked_by":[],"claim":null,"external_links":[],"children":[`+
		`{"key":"ACME-2","title":"A child","status":"backlog","subtree_done":0,"subtree_total":1,`+
		`"active_at":"2026-01-01T00:00:05Z","external_links":[]}]}`)
	rowWithNoChild := written(http.StatusOK, `{"key":"ACME-1","project":"ACME","title":"A parent","status":"triage","parent":null,"rank":"U",`+
		`"labels":[],"last_seq":3,"resolved_repo":"acme/widgets","blocked_by":[],"claim":null,"external_links":[],"children":[]}`)
	includeRefused := written(http.StatusBadRequest, `{"code":"INVALID_QUERY","error":"include names children, which this route does not answer"}`)
	detailV1Body := written(http.StatusOK, string(resultsFixture(t, "issue-with-a-backlog-child")))
	for _, tc := range []struct {
		name     string
		answers  []issueRowAnswer
		requests []madeRead
		want     []IssueChild
		// fails is the error text of a row that reads no children; "" where the read answers want.
		fails   string
		missing bool
		warns   []loggedLine
	}{
		{name: "a. a Dispatch with the read", answers: []issueRowAnswer{rowWithAChild}, requests: []madeRead{withChildren}, want: backlogChild},
		{name: "b. a Dispatch with neither /api/v2 read",
			answers:  []issueRowAnswer{issueRowFixture(t, http.StatusBadRequest, "query-key-unknown.json"), includeRefused, detailV1Body},
			requests: []madeRead{withChildren, detailV2, detailV1}, want: backlogChild,
			warns: []loggedLine{warned("400 QUERY_KEY_UNKNOWN", "GET /api/v2/issues/ACME-1?include=children"),
				warned("400 INVALID_QUERY", "GET /api/v1/issues/ACME-1")}},
		{name: "c. an answer with no children member", answers: []issueRowAnswer{issueRowFixture(t, http.StatusOK, "row.json")},
			requests: []madeRead{withChildren},
			fails:    "Dispatch's answer of GET /api/v2/issues/ACME-1?exclude=artifacts&include=children has no children member"},
		{name: "d. an issue that does not exist", answers: []issueRowAnswer{issueRowFixture(t, http.StatusNotFound, "issue-not-found.json")},
			requests: []madeRead{withChildren}, fails: "ISSUE_NOT_FOUND: no issue ACME-1", missing: true},
		{name: "e. an issue with no child", answers: []issueRowAnswer{rowWithNoChild}, requests: []madeRead{withChildren}, want: []IssueChild{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var made []madeRead
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				mu.Lock()
				made = append(made, madeRead{r.Method, r.URL.Path, r.URL.RawQuery})
				n := len(made)
				mu.Unlock()
				if n > len(tc.answers) {
					t.Errorf("request %d, %s %s?%s, is past the row's %d answers", n, r.Method, r.URL.Path, r.URL.RawQuery, len(tc.answers))
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				answer := tc.answers[n-1]
				w.Header().Set("Content-Type", answer.contentType)
				w.WriteHeader(answer.status)
				_, _ = io.WriteString(w, answer.body)
			}))
			defer server.Close()
			records := &keptRecords{}
			client := New(server.URL, BearerTransport(dispatchToken, nil), Logs(slog.New(records)))

			got, err := client.IssueChildren(context.Background(), "ACME-1")
			switch {
			case tc.fails == "" && err != nil:
				t.Errorf("IssueChildren = %v, want the children of ACME-1", err)
			case tc.fails != "" && (err == nil || err.Error() != tc.fails):
				t.Errorf("IssueChildren = %v, want the error %q", err, tc.fails)
			}
			var refusal *Error
			if tc.missing && (!errors.As(err, &refusal) || refusal.Code != IssueNotFound) {
				t.Errorf("IssueChildren = %#v, want Dispatch's 404 %s", err, IssueNotFound)
			}
			if Missing(err) != tc.missing {
				t.Errorf("Missing(%v) = %t, want %t", err, Missing(err), tc.missing)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("IssueChildren read %#v, want %#v", got, tc.want)
			}
			mu.Lock()
			requests := slices.Clone(made)
			mu.Unlock()
			if !slices.Equal(requests, tc.requests) {
				t.Errorf("requests = %q, want %q", requests, tc.requests)
			}
			if lines := records.kept(); !reflect.DeepEqual(lines, tc.warns) && (len(lines) != 0 || len(tc.warns) != 0) {
				t.Errorf("logged %#v, want %#v", lines, tc.warns)
			}
		})
	}
}

// The issue's row read keeps each external link Dispatch lists, by URL and kind, in Dispatch's
// order, and a link Dispatch names no kind of keeps none.
func TestIssueRowKeepsItsLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/ACME-1" || r.URL.RawQuery != "exclude=artifacts" {
			t.Fatalf("request = %s %s?%s, want GET /api/v2/issues/ACME-1?exclude=artifacts", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		writeJSON(t, w, map[string]any{"key": "ACME-1", "external_links": []map[string]any{{"url": "https://github.com/acme/widgets/pull/70", "kind": "github_pr"}, {"url": "https://tracker.example/ACME-1"}}})
	}))
	defer server.Close()
	issue, err := New(server.URL, BearerTransport(dispatchToken, nil)).IssueRow(context.Background(), "ACME-1")
	if err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	want := []IssueLink{{URL: "https://github.com/acme/widgets/pull/70", Kind: "github_pr"}, {URL: "https://tracker.example/ACME-1"}}
	if !reflect.DeepEqual(issue.Links, want) {
		t.Fatalf("the links = %+v, want %+v", issue.Links, want)
	}
}
