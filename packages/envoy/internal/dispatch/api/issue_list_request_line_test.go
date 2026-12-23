package api

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
)

// issueListCaptureDirEnv names a directory TestTheRequestLineNamesTheAdvancesFormAndNoID writes
// the request lines of the four forms of GET /api/v1/issues that the load harness's judge groups
// (advancesFormsCapture) to: packages/envoy/loadtest/testdata/accesslog holds them. Unset, the test
// writes nothing.
const issueListCaptureDirEnv = "ISSUE_LIST_CAPTURE_DIR"

// advancesFormsCapture is the file, under issueListCaptureDirEnv's directory, that holds the lines
// of GET /api/v1/issues with advances=<id>, advances=any, advances=none and two ids, in that order.
const advancesFormsCapture = "issue-list-advances-forms.txt"

// Each issue-list route names the form of its advances filter on its request line as
// advances_form, and never the priority it names: one for a single priority id, keyword where
// every value is none or any, several for any other set (an id beside a keyword, two ids). A query
// without advances names no form. The list of one priority is the lines that name one, so a
// reader of the log counts it apart from the keyword reads and the unions, though no line holds
// the id.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheRequestLineNamesTheAdvancesFormAndNoID(t *testing.T) {
	handler, _ := newTestHandlerWithStore(t)
	createTestProject(t, handler, "PA")
	first := createTestPriority(t, handler, map[string]any{"id": "request-line-first", "title": "The first priority"}, "alice").ID
	second := createTestPriority(t, handler, map[string]any{"id": "request-line-second", "title": "The second priority"}, "alice").ID
	logged := captureLog(t)

	routes := []struct{ pattern, path string }{
		{"/api/v1/issues", "/api/v1/issues"},
		{"/api/v2/issues", "/api/v2/issues"},
		{"/api/v2/projects/{key}/issues", "/api/v2/projects/PA/issues"},
	}
	rows := []struct {
		name  string
		query url.Values
		// form is the advances_form the line names, "" for none.
		form string
		// captured marks the rows of advancesFormsCapture, which GET /api/v1/issues writes.
		captured bool
	}{
		{name: "one priority", query: url.Values{"advances": {first}}, form: "one", captured: true},
		{name: "any", query: url.Values{"advances": {"any"}}, form: "keyword", captured: true},
		{name: "none", query: url.Values{"advances": {"none"}}, form: "keyword", captured: true},
		{name: "none and any", query: url.Values{"advances": {"none", "any"}}, form: "keyword"},
		{name: "a priority and any", query: url.Values{"advances": {first, "any"}}, form: "several"},
		{name: "two priorities", query: url.Values{"advances": {first, second}}, form: "several", captured: true},
		{name: "no advances", query: url.Values{"open": {"true"}}},
	}
	var captured []string
	for _, route := range routes {
		for _, row := range rows {
			target := route.path + "?" + row.query.Encode()
			mark := logged.Len()
			if response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusOK {
				t.Fatalf("GET %s = %d: %s", target, response.Code, response.Body.String())
			}
			lines := accesslogtest.Lines(logged.String()[mark:])
			if len(lines) != 1 {
				t.Fatalf("GET %s wrote %d request lines, want one:\n%s", target, len(lines), strings.Join(lines, "\n"))
			}
			line := lines[0]
			if pattern, _ := horizontest.Field(line, "route"); pattern != route.pattern {
				t.Fatalf("GET %s wrote a line of route %q, want %q: %s", target, pattern, route.pattern, line)
			}
			form, named := horizontest.Field(line, "advances_form")
			if form != row.form || named != (row.form != "") {
				t.Errorf("%s, %s: the line names advances_form %q (named %v), want %q: %s", route.pattern, row.name, form, named, row.form, line)
			}
			for _, id := range []string{first, second} {
				if strings.Contains(line, id) {
					t.Errorf("%s, %s: the line holds the priority id %s: %s", route.pattern, row.name, id, line)
				}
			}
			if row.captured && route.pattern == "/api/v1/issues" {
				captured = append(captured, line)
			}
		}
	}
	if dir := os.Getenv(issueListCaptureDirEnv); dir != "" && !t.Failed() {
		if err := os.WriteFile(filepath.Join(dir, advancesFormsCapture), []byte(strings.Join(captured, "\n")+"\n"), 0o644); err != nil {
			t.Fatalf("write %s to %s: %v", advancesFormsCapture, dir, err)
		}
	}
}
