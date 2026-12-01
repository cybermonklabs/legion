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
	"sync"
	"testing"
	"time"
)

// resultsFixture is one of Dispatch's answers of its results read, as Dispatch's own
// TestTheResultsReadOfEachState wrote it (packages/contracts/fixtures/dispatch-results).
func resultsFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-results", name+".json"))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	return body
}

// The read of an issue's checks decodes every field the close reads of Dispatch's own answers,
// one fixture for each state: what each check is compared with and why nothing is, its answer and
// reason, its deciding results and their commit, the current deploy of a live check, and each
// subject of a before_merge check. The read asks GET /api/v1/issues/{key}/results with no query,
// and the read at one commit asks ?at=<commit>.
func TestIssueResultsReadsEachCheckState(t *testing.T) {
	const (
		merge = "a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0"
		c1    = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
		c2    = "2222222222222222222222222222222222222222"
		c0    = "c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0"
	)
	onMain := []CheckBasis{{Kind: BasisBranch, Branch: "main", MergeCommit: merge}}
	// The fixture's placeholder of the deploy's time: the second time of its answer, after the result.
	deployed := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	for _, tc := range []struct {
		fixture, check string
		want           CheckBlock
	}{
		{"code-pass", "k5", CheckBlock{BlockID: "k5", When: CheckAfterMerge, ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsYes, Results: []string{"00000000-0000-4000-8000-000000000002"}, Commit: c1}}},
		{"code-fail", "k5", CheckBlock{BlockID: "k5", When: CheckAfterMerge, ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonFail, Results: []string{"00000000-0000-4000-8000-000000000002"}, Commit: c1}}},
		{"code-pass-then-newer-fail", "k5", CheckBlock{BlockID: "k5", When: CheckAfterMerge, ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonFail, Commit: c2}}},
		{"code-pass-and-fail", "k5", CheckBlock{BlockID: "k5", When: CheckAfterMerge, ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonPassAndFail, Commit: c1}}},
		{"code-no-result", "k5", CheckBlock{BlockID: "k5", When: CheckAfterMerge, ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}}},
		{"code-no-merge", "k5", CheckBlock{BlockID: "k5", When: CheckAfterMerge, ComparedWith: []CheckBasis{}, ComparedNothing: "not_merged",
			PassStands: PassStands{Answer: PassStandsNo, Reason: PassStandsReasonNoResult}}},
		{"live-no-deploy", "live", CheckBlock{BlockID: "live", When: CheckAfterMerge, Subject: CheckSubjectProduction, Program: "renderer", ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonNoDeploy}}},
		{"live-no-result-from-deploy", "live", CheckBlock{BlockID: "live", When: CheckAfterMerge, Subject: CheckSubjectProduction, Program: "renderer", ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonNoResultFromDeploy, Deploy: &CheckDeploy{Program: "renderer", Commit: c1, DeployedAt: deployed}}}},
		{"live-program-not-named", "live", CheckBlock{BlockID: "live", When: CheckAfterMerge, Subject: CheckSubjectProduction, ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonProgramNotNamed}}},
		{"live-deploy-not-merged", "live", CheckBlock{BlockID: "live", When: CheckAfterMerge, Subject: CheckSubjectProduction, Program: "renderer", ComparedWith: onMain,
			PassStands: PassStands{Answer: PassStandsUnknown, Reason: PassStandsReasonDeployNotMerged, Deploy: &CheckDeploy{Program: "renderer", Commit: c0, DeployedAt: deployed}}}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			body := resultsFixture(t, tc.fixture)
			var asked []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assertBearer(t, r)
				asked = append(asked, r.Method+" "+r.URL.RequestURI())
				_, _ = w.Write(body)
			}))
			defer server.Close()
			client := New(server.URL, BearerTransport(dispatchToken, nil))
			read, err := client.IssueResults(context.Background(), "ACME-1")
			if err != nil {
				t.Fatalf("read the results: %v", err)
			}
			if _, err := client.IssueResultsAt(context.Background(), "ACME-1", c1); err != nil {
				t.Fatalf("read the results at %s: %v", c1, err)
			}
			if want := []string{"GET /api/v1/issues/ACME-1/results", "GET /api/v1/issues/ACME-1/results?at=" + c1}; !reflect.DeepEqual(asked, want) {
				t.Fatalf("asked %q, want %q", asked, want)
			}
			if read.Issue != "ACME-1" || read.VerificationArtifactID == "" || len(read.Checks) != 1 {
				t.Fatalf("the read = %+v, want ACME-1's one check and its document", read)
			}
			got := read.Checks[0]
			got.ArtifactID = ""
			if tc.want.PassStands.Results == nil {
				got.PassStands.Results = nil
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("the check = %+v, want %+v", got, tc.want)
			}
		})
	}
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
// order: the merge read takes a link to a pull request as a candidate of the issue's merge.
func TestIssueRowKeepsItsLinks(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/ACME-1" || r.URL.RawQuery != "exclude=artifacts" {
			t.Fatalf("request = %s %s?%s, want GET /api/v2/issues/ACME-1?exclude=artifacts", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		_, _ = w.Write([]byte(`{"key":"ACME-1","project":"ACME","title":"ACME-1","status":"done","parent":null,"rank":"A","labels":[],"last_seq":9,` +
			`"resolved_repo":"acme/widgets","blocked_by":[],"claim":null,"external_links":[` +
			`{"url":"https://github.com/acme/widgets/pull/70","kind":"github_pr"},{"url":"https://tracker.example/ACME-1"}]}`))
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
