package dispatch

import (
	"context"
	"encoding/json"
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

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

var resultsFixtureDir = filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-results")

func resultsFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(resultsFixtureDir, name+".json"))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return body
}

func TestIssueResultsReadsEachCheckState(t *testing.T) {
	const (
		document    = "00000000-0000-4000-8000-000000000001"
		widgets     = "acme/widgets"
		first       = "00000000-0000-4000-8000-000000000002"
		second      = "00000000-0000-4000-8000-000000000003"
		merge       = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
		c0          = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
		c1          = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		c2          = "2222222222222222222222222222222222222222"
		mergedHead  = "1111111111111111111111111111111111111111"
		openHead    = "2222222222222222222222222222222222222222"
		partHead    = "0123456789abcdef0123456789abcdef01234567"
		linkedMerge = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		m2          = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
		onMain      = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	)
	mainAtMerge := []CheckBasis{{Kind: CheckBasisBranch, Branch: "main", MergeCommit: merge}}
	linkedBranches := []CheckBasis{{Kind: CheckBasisBranch, Branch: "main"}, {Kind: CheckBasisBranch, Repo: "acme/tools", Branch: "main", MergeCommit: linkedMerge}}
	pullRequest := func(number int) *int { return &number }
	heads := []CheckBasis{
		{Kind: CheckBasisPullRequest, Commit: openHead, PullRequest: pullRequest(102), Applicability: CheckBasisApplicable},
		{Kind: CheckBasisPullRequest, Commit: mergedHead, PullRequest: pullRequest(101), Merged: true, Applicability: CheckBasisApplicable},
	}
	openSubjectNoResult := []PassStandsSubject{{Basis: heads[0], Answer: PassStandsNo, Reason: PassStandsReasonNoResult}}
	atMergedHead := []CheckBasis{{Kind: CheckBasisNamed, Repo: widgets, Commit: mergedHead}}
	partMerged := CheckBasis{Kind: CheckBasisPullRequest, Commit: partHead, PullRequest: pullRequest(1), Merged: true, Applicability: CheckBasisApplicable}
	deployed := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	cases := []struct {
		fixture      string
		at           string
		expectedRepo string
		checks       []CheckBlock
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
			{BlockID: "k5", When: CheckAfterMerge, ComparedWith: []CheckBasis{{Kind: CheckBasisBranch, Branch: "main", MergeCommit: m2}},
				PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}},
			{BlockID: "k6", When: CheckDefaultBranch, ComparedWith: []CheckBasis{{Kind: CheckBasisBranch, Branch: "main", MergeCommit: m2}},
				PassStands: PassStands{Answer: PassStandsYes, Results: []string{first}, Commit: onMain}},
		}},
		{fixture: "default-branch-merged-elsewhere-not-landed", checks: []CheckBlock{
			{BlockID: "k5", When: CheckAfterMerge, ComparedWith: []CheckBasis{}, ComparedNothing: "not_merged",
				PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}},
			{BlockID: "k6", When: CheckDefaultBranch, ComparedWith: []CheckBasis{{Kind: CheckBasisBranch, Branch: "main"}},
				PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}},
		}},
		{fixture: "before-merge-second-pull-request-open", checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: heads,
			PassStands: PassStands{Answer: PassStandsNo, Subjects: openSubjectNoResult}}}},
		{fixture: "before-merge-at-first-head", at: mergedHead, checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: atMergedHead,
			PassStands: PassStands{Answer: PassStandsYes, Results: []string{first}, Commit: mergedHead}}}},
		{fixture: "before-merge-fail-at-first-head", at: mergedHead, checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: atMergedHead,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonFail, Results: []string{first}, Commit: mergedHead}}}},
		{fixture: "before-merge-no-result-at-first-head", at: mergedHead, checks: []CheckBlock{{BlockID: "k1", When: CheckBeforeMerge, ComparedWith: atMergedHead,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}}}},
		{fixture: "before-merge-part-merged-first", expectedRepo: "example-org/example-repo", checks: []CheckBlock{{BlockID: "part", When: CheckBeforeMerge, Branches: []string{"legion/ACME-1-p1"},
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
	read := func(t *testing.T, body []byte, key, at, repo string) (IssueResults, string, error) {
		t.Helper()
		var asked []string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assertBearer(t, r)
			if got := r.Header.Values("Dispatch-Check-Applicability"); !slices.Equal(got, []string{"1"}) {
				t.Errorf("applicability request header = %v, want one value of 1", got)
			}
			asked = append(asked, r.Method+" "+r.URL.RequestURI())
			_, _ = w.Write(body)
		}))
		defer server.Close()
		client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
		var decoded IssueResults
		var err error
		if at == "" {
			decoded, err = client.IssueResults(context.Background(), key)
		} else {
			decoded, err = client.IssueResultsAt(context.Background(), key, at, repo)
		}
		if len(asked) != 1 {
			t.Fatalf("the read sent %q, want one request", asked)
		}
		return decoded, asked[0], err
	}
	for _, tc := range cases {
		t.Run(tc.fixture, func(t *testing.T) {
			repo, request := "", "GET /api/v1/issues/ACME-1/results"
			if tc.at != "" {
				repo = widgets
				request += "?at=" + tc.at + "&at_repo=acme%2Fwidgets"
			}
			got, asked, err := read(t, resultsFixture(t, tc.fixture), "ACME-1", tc.at, repo)
			if err != nil {
				t.Fatalf("read the results at %q: %v", tc.at, err)
			}
			if asked != request {
				t.Fatalf("asked %q, want %q", asked, request)
			}
			checks := slices.Clone(tc.checks)
			expectedRepo := tc.expectedRepo
			if expectedRepo == "" {
				expectedRepo = widgets
			}
			for index := range checks {
				checks[index].ArtifactID = document
				checks[index].Repo = expectedRepo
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
		read := map[string]bool{
			"issue-with-a-backlog-child":                      true,
			"before-merge-fail-second-pull-request-open":      true,
			"before-merge-no-result-second-pull-request-open": true,
		}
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
			got, _, err := read(t, body, "ACME-2", at, "")
			if want := `read the results of ACME-2: Dispatch answered the results of "ACME-1"`; err == nil || err.Error() != want {
				t.Fatalf("a read of ACME-2 at %q answered ACME-1's results: error %v, want %q", at, err, want)
			}
			if !reflect.DeepEqual(got, IssueResults{}) {
				t.Fatalf("a read of ACME-2 at %q refused ACME-1's answer yet gave %+v", at, got)
			}
		}
	})
}

func TestIssueResultsAtScopesTheHTTPReadToItsRepository(t *testing.T) {
	t.Parallel()
	const head = "1111111111111111111111111111111111111111"
	const one, two = "acme/widgets", "acme/tools"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/ACME-1/results" || r.URL.Query().Get("at") != head {
			t.Errorf("the real client sent a different result request: %s %s", r.Method, r.URL.RequestURI())
		}
		repo := r.URL.Query().Get("at_repo")
		results := IssueResults{Issue: "ACME-1"}
		add := func(repo, answer string) {
			results.Checks = append(results.Checks, CheckBlock{BlockID: "unit", When: CheckBeforeMerge,
				ComparedWith: []CheckBasis{{Kind: CheckBasisNamed, Repo: repo, Commit: head}},
				PassStands:   PassStands{Answer: answer}})
		}
		switch repo {
		case one:
			add(one, PassStandsYes)
		case two:
			add(two, PassStandsNo)
		default:
			add(one, PassStandsYes)
			add(two, PassStandsNo)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(results); err != nil {
			t.Errorf("encode repository result: %v", err)
		}
	}))
	defer server.Close()
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil))
	for _, tc := range []struct{ repo, answer string }{{one, PassStandsYes}, {two, PassStandsNo}} {
		got, err := client.IssueResultsAt(t.Context(), "ACME-1", head, tc.repo)
		if err != nil || len(got.Checks) != 1 {
			t.Fatalf("the HTTP result for %s was not scoped: checks=%+v, error=%v", tc.repo, got.Checks, err)
		}
		check := got.Checks[0]
		if len(check.ComparedWith) != 1 || check.ComparedWith[0].Repo != tc.repo || check.ComparedWith[0].Commit != head ||
			check.PassStands.Answer != tc.answer {
			t.Fatalf("shared SHA results from another repository answered %s: %+v", tc.repo, check)
		}
	}
}

func TestIssueChildrenReadsTheChildrenAndFallsBackOnADispatchWithoutTheRead(t *testing.T) {
	const fallback = "Dispatch does not serve the issue children read; reading the issue's whole detail"
	withChildren := madeRead{http.MethodGet, "/api/v2/issues/ACME-1", "exclude=artifacts&include=children"}
	detailV2 := madeRead{http.MethodGet, "/api/v2/issues/ACME-1", "include=children"}
	detailV1 := madeRead{http.MethodGet, "/api/v1/issues/ACME-1", "referenced_by_count=none"}
	written := func(status int, body string) issueRowAnswer {
		return issueRowAnswer{status: status, contentType: "application/json", body: body}
	}
	backlogChild := []IssueChild{{Key: "ACME-2", Status: "backlog"}}
	rowWithAChild := written(http.StatusOK, `{"key":"ACME-1","project":"ACME","title":"A parent","status":"triage","parent":null,"rank":"U",`+
		`"labels":[],"last_seq":3,"resolved_repo":"acme/widgets","blocked_by":[],"claim":null,"external_links":[],"children":[`+
		`{"key":"ACME-2","title":"A child","status":"backlog","subtree_done":0,"subtree_total":1,`+
		`"active_at":"2026-01-01T00:00:05Z","external_links":[],"blockers":[]}]}`)
	rowWithNoChild := written(http.StatusOK, `{"key":"ACME-1","project":"ACME","title":"A parent","status":"triage","parent":null,"rank":"U",`+
		`"labels":[],"last_seq":3,"resolved_repo":"acme/widgets","blocked_by":[],"claim":null,"external_links":[],"children":[]}`)
	includeRefused := written(http.StatusBadRequest, `{"code":"INVALID_QUERY","error":"include names children, which this route does not answer"}`)
	detailV1Body := written(http.StatusOK, string(resultsFixture(t, "issue-with-a-backlog-child")))
	for _, tc := range []struct {
		name     string
		answers  []issueRowAnswer
		requests []madeRead
		want     []IssueChild
		fails    string
		missing  bool
		warns    []loggedLine
	}{
		{name: "a. a Dispatch with the read", answers: []issueRowAnswer{rowWithAChild}, requests: []madeRead{withChildren}, want: backlogChild},
		{name: "b. a Dispatch with neither /api/v2 read",
			answers:  []issueRowAnswer{issueRowFixture(t, http.StatusBadRequest, "query-key-unknown.json"), includeRefused, detailV1Body},
			requests: []madeRead{withChildren, detailV2, detailV1}, want: backlogChild,
			warns: []loggedLine{issueFallbackWarning(fallback, withChildren, detailV2, "400 Bad Request"),
				issueFallbackWarning(fallback, detailV2, detailV1, "400 Bad Request")}},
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
			client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil), Logs(slog.New(records)))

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

func TestIssueRowKeepsItsLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/ACME-1" || r.URL.RawQuery != "exclude=artifacts" {
			t.Fatalf("request = %s %s?%s, want GET /api/v2/issues/ACME-1?exclude=artifacts", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		writeJSON(t, w, map[string]any{"key": "ACME-1", "external_links": []map[string]any{{"url": "https://github.com/acme/widgets/pull/70", "kind": "github_pr"}, {"url": "https://tracker.example/ACME-1"}}})
	}))
	defer server.Close()
	issue, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).IssueRow(context.Background(), "ACME-1")
	if err != nil {
		t.Fatalf("read the issue: %v", err)
	}
	want := []IssueLink{{URL: "https://github.com/acme/widgets/pull/70", Kind: "github_pr"}, {URL: "https://tracker.example/ACME-1"}}
	if !reflect.DeepEqual(issue.Links, want) {
		t.Fatalf("the links = %+v, want %+v", issue.Links, want)
	}
}
