package daemon

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestCIFixBriefUsesStructuredJobURL(t *testing.T) {
	t.Parallel()
	const (
		issue         = "ACME-1"
		repo          = "acme/widgets"
		head          = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		otherHead     = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		check         = "c1"
		job           = "go-checks"
		jobURL        = "https://github.com/acme/widgets/actions/runs/41/job/42"
		diagnosticURL = "https://logs.example.test/diagnostics/42"

		ciRepo         = `,"repo":"` + repo + `"`
		ciCommit       = `,"commit":"` + head + `"`
		ciResult       = `,"result":"ci-run:42"`
		ciURL          = `,"url":"` + jobURL + `"`
		resultID       = `,"id":"ci-run:42"`
		resultCommit   = `,"commit_sha":"` + head + `"`
		matchingCI     = ciRepo + ciCommit + ciResult
		matchingResult = resultID + resultCommit
	)
	fix := &record.CIFixStart{Repo: repo, Head: head, Checks: []string{check}}
	for _, tc := range []struct {
		name         string
		ciFields     string
		resultFields string
		wantPage     bool
	}{
		{name: "no_structured_url", ciFields: matchingCI, resultFields: matchingResult},
		{name: "structured_url", ciFields: matchingCI + ciURL, resultFields: matchingResult, wantPage: true},
		{name: "missing_ci_repo", ciFields: ciCommit + ciResult + ciURL, resultFields: matchingResult},
		{name: "wrong_ci_repo", ciFields: `,"repo":"acme/other"` + ciCommit + ciResult + ciURL, resultFields: matchingResult},
		{name: "missing_ci_commit", ciFields: ciRepo + ciResult + ciURL, resultFields: matchingResult},
		{name: "wrong_ci_commit", ciFields: ciRepo + `,"commit":"` + otherHead + `"` + ciResult + ciURL, resultFields: matchingResult},
		{name: "missing_result_id", ciFields: ciRepo + ciCommit + ciURL, resultFields: resultCommit},
		{name: "unmatched_result_id", ciFields: ciRepo + ciCommit + `,"result":"ci-run:99"` + ciURL, resultFields: matchingResult},
		{name: "missing_result_commit", ciFields: matchingCI + ciURL, resultFields: resultID},
		{name: "wrong_result_commit", ciFields: matchingCI + ciURL, resultFields: resultID + `,"commit_sha":"` + otherHead + `"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/"+issue+"/results" || r.URL.Query().Get("at") != head {
					t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL)
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{
					"issue": %q,
					"checks": [{
						"block_id": %q,
						"ci_check": %q,
						"ci": {"run": %q, "state": "fail", "case": "failure"%s},
						"results": [{"observed": "conclusion: failure\nSee diagnostic output:\n%s"%s}]
					}]
				}`, issue, check, job, job, tc.ciFields, diagnosticURL, tc.resultFields)
			}))
			t.Cleanup(server.Close)
			runner := &outbox{dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport), log: quietLogger()}
			brief := runner.ciFixBrief(t.Context(), issue, fix)
			if !strings.Contains(brief, `CI job "go-checks"`) {
				t.Errorf("brief must name the CI job, got %q", brief)
			}
			if tc.wantPage {
				if !strings.Contains(brief, "Job page: "+jobURL) {
					t.Errorf("brief must show the structured job page %q, got %q", jobURL, brief)
				}
				if strings.Contains(brief, "Job page: "+diagnosticURL) {
					t.Errorf("brief must not show diagnostics as the job page, got %q", brief)
				}
			} else if strings.Contains(brief, "Job page:") {
				t.Errorf("brief must not show a job page, got %q", brief)
			}
		})
	}
}

func TestCIFixBriefNamesTheJobWhenTheResultReadFails(t *testing.T) {
	t.Parallel()
	const (
		issue = "ACME-1"
		head  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		job   = "ci / go-checks"
		doc   = "check-doc"
		text  = ":::check{#c1 ci_check=\"ci / go-checks\"}\nCheck the Go changes.\n:::\n"
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.RequestURI() {
		case "/api/v1/issues/" + issue + "/results?at=" + head:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"code":"UNAVAILABLE","error":"results temporarily unavailable"}`)
		case "/api/v1/issues/" + issue + "/artifacts":
			_, _ = fmt.Fprintf(w, `[{"id":%q,"kind":"doc","slug":"checks","role":"verification","versions":[{"number":7}]}]`, doc)
		case "/api/v1/artifacts/" + doc + "/versions/7?blocks=true":
			_, _ = fmt.Fprintf(w, `{"markdown":%q,"number":7,"blocks":[{"type":"check","id":"c1","from":0,"to":%d,"attributes":[{"name":"ci_check","value":%q,"kind":"string"}]}]}`, text, len(text)-1, job)
		case "/api/v1/artifacts/" + doc:
			_, _ = fmt.Fprintf(w, `{"issue_key":%q}`, issue)
		default:
			t.Errorf("unexpected Dispatch request: %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	runner := &outbox{dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport), log: quietLogger()}
	brief := runner.ciFixBrief(t.Context(), issue, &record.CIFixStart{Repo: "acme/widgets", Head: head, Checks: []string{"c1"}})
	if !strings.Contains(brief, `CI job "`+job+`"`) || !strings.Contains(brief, head) || strings.Contains(brief, "Job page:") {
		t.Fatalf("without a results read, want the job from the Verification block and no unverified job page; got %q", brief)
	}
}
