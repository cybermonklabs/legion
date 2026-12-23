package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// TestEveryRouteThatReadsAKeyReadsTheKeyCasesByOneRule reads the shared key cases
// (internal/dispatch/text/testdata/cases/keys.json) through each reader of a key the API holds,
// each against its column:
//   - issue_key: GET /api/v1/issues/resolve?ref= and GET /api/v2/issues?ref= read the input as a
//     native key (none is an issue here, so 404 and an empty list) exactly where it is a whole
//     issue key, and refuse it 400 INVALID_ISSUE_REF otherwise, since no input is an
//     owner/repo#n; the related reads refuse it as exclude_issue (GET and POST) and in
//     exclude_issues (POST) 400 EXCLUDE_ISSUE_INPUT for its shape exactly where it is no key, and
//     as no issue of the project where it is one; DISPATCH_SPEC_ROOTS (parseSpecRoots) takes it
//     as a root exactly where it is a key; the near-copy gate leaves out of its scored terms
//     (nearCopyScoreTerms) the lexeme of an input written without a lowercase letter exactly where
//     the input is a key, a lexeme being the key lower-cased; and GET /api/v1 and /api/v2
//     ci-verification, with every other parameter valid and a broker token's caller
//     (TestCIVerificationRefusesAnIncompleteOrInvalidHeadQuery's), refuse the input as issue
//     400 INVALID_QUERY exactly where it is no key, and read it as a key otherwise;
//   - project_key: GET /api/v1/related-checks?project= refuses it 400 INVALID_PROJECT exactly
//     where it is no project key;
//   - as_word: the near-copy gate's title rule (duplicateTitleKeyPattern, in Postgres) finds in a
//     title that is the input exactly the input's as_word keys, and duplicateNamesAnotherIssue
//     holds against a candidate titled for another issue exactly where it finds one;
//   - result_word: a result line, with the projects INFRA and CORE held (lineWordsFor), drops the
//     input exactly where result_word says.
//
// An issue key is text.IssueKeyShape whole: a number from 1 up with no leading zero, as Dispatch
// numbers its issues, so CORE-0 and INFRA-007 are no key in any of these readers.
// If this test fails because it is brittle, delete it.
func TestEveryRouteThatReadsAKeyReadsTheKeyCasesByOneRule(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../text/testdata/cases/keys.json")
	if err != nil {
		t.Fatalf("read the key cases: %v", err)
	}
	var cases []struct {
		Input      string   `json:"input"`
		IssueKey   bool     `json:"issue_key"`
		ProjectKey bool     `json:"project_key"`
		AsWord     []string `json:"as_word"`
		ResultWord bool     `json:"result_word"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil || len(cases) == 0 {
		t.Fatalf("read %d key cases: %v", len(cases), err)
	}
	handler, database := newTestHandlerWithStore(t)
	const project = "KEYCASE"
	createSuggestionProject(t, handler, project)
	words := lineWordsFor([]string{"INFRA", "CORE"}, text.Origins{})
	titleKeys := `select coalesce((select array_agg(m[1] order by n)
	                 from regexp_matches($1::text, '` + duplicateTitleKeyPattern + `', 'g') with ordinality r(m, n)), '{}'),
	              ` + duplicateNamesAnotherIssue("$1::text") + `
	         from (select 'ZZ-9 is another issue'::text as title, 'ZZ-9'::text as key) i`
	verification := newBrokerTokenRig(t)
	verifier := newBrokerCaller(t)
	const verifierToken = "key-cases-ci-verification-reader"
	verification.broker.Says(verifierToken, readOnlyToken(verifier.jkt))

	for _, c := range cases {
		t.Run(c.Input, func(t *testing.T) {
			// refused reports whether response is a 400 of code.
			refused := func(response *httptest.ResponseRecorder, code string) bool {
				return response.Code == http.StatusBadRequest && strings.Contains(response.Body.String(), `"`+code+`"`)
			}

			resolve := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/resolve?"+url.Values{"ref": {c.Input}}.Encode(), nil, "alice")
			if c.IssueKey && resolve.Code != http.StatusNotFound || !c.IssueKey && !refused(resolve, "INVALID_ISSUE_REF") {
				t.Errorf("GET /api/v1/issues/resolve?ref=%s: status=%d body=%s, want 404 as a key no issue holds: %t (issue_key), else 400 INVALID_ISSUE_REF",
					c.Input, resolve.Code, resolve.Body.String(), c.IssueKey)
			}
			listed := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?"+url.Values{"ref": {c.Input}}.Encode(), nil, "alice")
			if c.IssueKey && listed.Code != http.StatusOK || !c.IssueKey && !refused(listed, "INVALID_ISSUE_REF") {
				t.Errorf("GET /api/v2/issues?ref=%s: status=%d body=%s, want 200 as a key: %t (issue_key), else 400 INVALID_ISSUE_REF",
					c.Input, listed.Code, listed.Body.String(), c.IssueKey)
			}

			excluded := map[string]*httptest.ResponseRecorder{
				"GET exclude_issue": dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/"+project+"/related?"+url.Values{
					"title": {"Zymurgy ledger"}, "exclude_issue": {c.Input},
				}.Encode(), nil, "alice"),
				"POST exclude_issue": dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/related", map[string]any{
					"title": "Zymurgy ledger", "exclude_issue": c.Input,
				}, "alice"),
				"POST exclude_issues": dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/related", map[string]any{
					"title": "Zymurgy ledger", "exclude_issues": []string{c.Input},
				}, "alice"),
			}
			for read, response := range excluded {
				body := response.Body.String()
				if !refused(response, "EXCLUDE_ISSUE_INPUT") || strings.Contains(body, "is not an issue key") == c.IssueKey {
					t.Errorf("%s %s: status=%d body=%s, want 400 EXCLUDE_ISSUE_INPUT for its shape: %t (issue_key %t), else as no issue of %s",
						read, c.Input, response.Code, body, !c.IssueKey, c.IssueKey, project)
				}
			}

			if roots, err := parseSpecRoots(c.Input); c.IssueKey && (err != nil || !slices.Equal(roots, []string{c.Input})) || !c.IssueKey && err == nil {
				t.Errorf("parseSpecRoots(%q) = %q, %v, want it taken as the one root exactly where issue_key is %t", c.Input, roots, err, c.IssueKey)
			}

			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/ci-verification?" + ciVerificationQueryValues(c.Input, ciVerificationHead()).Encode()
				response := verification.serve(verifier.presenting(t, http.MethodGet, path, verifierToken, nil))
				if refused(response, "INVALID_QUERY") == c.IssueKey {
					t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY exactly where the issue is no key, issue_key being %t",
						path, response.Code, response.Body.String(), c.IssueKey)
				}
			}

			checks := dispatchRequest(t, handler, http.MethodGet, "/api/v1/related-checks?"+url.Values{"project": {c.Input}}.Encode(), nil, "alice")
			if c.ProjectKey && checks.Code != http.StatusOK || !c.ProjectKey && !refused(checks, "INVALID_PROJECT") {
				t.Errorf("GET /api/v1/related-checks?project=%s: status=%d body=%s, want 200 as a project key: %t (project_key), else 400 INVALID_PROJECT",
					c.Input, checks.Code, checks.Body.String(), c.ProjectKey)
			}

			if c.Input == strings.ToUpper(c.Input) {
				lexeme := strings.ToLower(c.Input)
				kept, _ := nearCopyScoreTerms(relatedTerms{Terms: []relatedTerm{{Lexeme: lexeme, IDF: 1}}}, map[string]bool{})
				if dropped := len(kept) == 0; dropped != c.IssueKey {
					t.Errorf("nearCopyScoreTerms leaves out the lexeme %q: %t, want issue_key %t", lexeme, dropped, c.IssueKey)
				}
			}

			var found []string
			var namesAnother bool
			if err := database.Pool.QueryRow(context.Background(), titleKeys, c.Input).Scan(&found, &namesAnother); err != nil {
				t.Fatalf("read the title rule's keys of %q: %v", c.Input, err)
			}
			if !slices.Equal(found, c.AsWord) {
				t.Errorf("duplicateTitleKeyPattern finds %q in the title %q, want as_word %q", found, c.Input, c.AsWord)
			}
			if namesAnother != (len(c.AsWord) > 0) {
				t.Errorf("duplicateNamesAnotherIssue of the title %q against a candidate titled for ZZ-9 = %t, want %t, as_word being %q",
					c.Input, namesAnother, len(c.AsWord) > 0, c.AsWord)
			}

			if dropped := words.keep(c.Input) != c.Input; dropped != c.ResultWord {
				t.Errorf("a result line keeps %q of %q: it drops the input %t, want result_word %t", words.keep(c.Input), c.Input, dropped, c.ResultWord)
			}
		})
	}
}
