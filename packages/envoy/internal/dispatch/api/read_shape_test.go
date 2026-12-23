package api

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// readShapeField is the read_shape field of an access-log line as the log's text handler writes
// it: quoted where its value holds `=`, a space or a quote, bare otherwise.
var readShapeField = regexp.MustCompile(` read_shape=("(?:[^"\\]|\\.)*"|[^ ]*)`)

// readShapeOf is the read_shape an access-log line names, and whether it names one.
func readShapeOf(t *testing.T, line string) (string, bool) {
	t.Helper()
	match := readShapeField.FindStringSubmatch(line)
	if match == nil {
		return "", false
	}
	if !strings.HasPrefix(match[1], `"`) {
		return match[1], true
	}
	shape, err := strconv.Unquote(match[1])
	if err != nil {
		t.Fatalf("the read_shape of access-log line %q does not unquote: %v", line, err)
	}
	return shape, true
}

// lastAccessLine is the newest access-log line logged holds, which must be route's: the line of
// the request a test just sent.
func lastAccessLine(t *testing.T, logged *logBuffer, route string) string {
	t.Helper()
	lines := accessLines(t, logged)
	if len(lines) == 0 {
		t.Fatalf("no access-log line was written for a request of %s", route)
	}
	line := lines[len(lines)-1]
	if !strings.Contains(line, " route="+route+" ") {
		t.Fatalf("the newest access-log line is no line of %s: %s", route, line)
	}
	return line
}

// The issue read names on its access line the members of exclude= and include= it was read with,
// sorted, as the route parsed them: the boot read, exclude=artifacts alone, is told apart from the
// daemon's children read and from every other read of the path, and two spellings of one read name
// one shape. A read with no query names none. A /api/v2 list names whether issue= and slug= were
// given and never their values, beside its include= members and its page size, and with no query
// its page size alone. The /api/v1 issue read names none with no query, and
// referenced_by_count=none alone when it is read without the issue's own backlink count.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheIssueReadV2NotesItsShape(t *testing.T) {
	handler, _ := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "SHAPE")
	issue := createReferenceAPIIssue(t, handler, "SHAPE")
	document := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "shape-notes.md", "# Shape notes\n\nThe read's form.\n").Artifact
	logged := captureLog(t)

	issueRead := "/api/v2/issues/" + issue.Key
	projectList := "/api/v2/projects/SHAPE/artifacts"
	for _, row := range []struct {
		name, target, route string
		// shape is the read_shape the line names, "" for none.
		shape string
	}{
		{name: "the boot read", target: issueRead + "?exclude=artifacts", route: "/api/v2/issues/{key}", shape: "exclude=artifacts"},
		{name: "the children read", target: issueRead + "?exclude=artifacts&include=children", route: "/api/v2/issues/{key}",
			shape: "exclude=artifacts;include=children"},
		{name: "no query", target: issueRead, route: "/api/v2/issues/{key}"},
		{name: "progress before children", target: issueRead + "?include=progress,children", route: "/api/v2/issues/{key}",
			shape: "include=children,progress"},
		{name: "children before progress", target: issueRead + "?include=children,progress", route: "/api/v2/issues/{key}",
			shape: "include=children,progress"},
		{name: "a project list naming an issue, a slug and text",
			target: projectList + "?" + url.Values{"issue": {issue.Key}, "slug": {document.Slug}, "include": {"text"}}.Encode(),
			route:  "/api/v2/projects/{key}/artifacts", shape: "include=text;issue=set;limit=20;slug=set"},
		{name: "the project list with no query", target: projectList, route: "/api/v2/projects/{key}/artifacts", shape: "limit=50"},
		{name: "the v1 issue read", target: "/api/v1/issues/" + issue.Key, route: "/api/v1/issues/{key}"},
		{name: "the v1 issue read with no count", target: "/api/v1/issues/" + issue.Key + "?referenced_by_count=none",
			route: "/api/v1/issues/{key}", shape: "referenced_by_count=none"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodGet, row.target, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", row.target, response.Code, response.Body.String())
			}
			line := lastAccessLine(t, logged, row.route)
			shape, noted := readShapeOf(t, line)
			switch {
			case row.shape == "" && noted:
				t.Errorf("GET %s wrote read_shape %q, want none: %s", row.target, shape, line)
			case row.shape != "" && shape != row.shape:
				t.Errorf("GET %s wrote read_shape %q (named %t), want %q: %s", row.target, shape, noted, row.shape, line)
			}
			for _, value := range []string{issue.Key, document.Slug} {
				if strings.Contains(shape, value) {
					t.Errorf("GET %s wrote read_shape %q, which holds the value %q its query gave", row.target, shape, value)
				}
			}
			if strings.HasPrefix(row.route, "/api/v2/projects/") && strings.Contains(line, issue.Key) {
				t.Errorf("GET %s wrote a line that holds the issue key %s its query gave: %s", row.target, issue.Key, line)
			}
		})
	}
}

// The one Inbox read names its counts form on its access line as read_shape=shape=counts, and its
// list, the route's default form, names no read_shape; neither line carries an attribute of its
// own for the form (dispatch://INFRA-1152, the read's production readings compare by read_shape).
// If this test fails because it is brittle, delete it.
func TestTheInboxReadNotesItsShape(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	handler, _ := newTestHandlerWithStore(t)
	logged := captureLog(t)
	for _, row := range []struct{ target, shape string }{
		{target: "/api/v2/me/inbox"},
		{target: "/api/v2/me/inbox?shape=counts", shape: "shape=counts"},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, row.target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", row.target, response.Code, response.Body.String())
		}
		line := lastAccessLine(t, logged, "/api/v2/me/inbox")
		if shape, noted := readShapeOf(t, line); shape != row.shape || noted != (row.shape != "") {
			t.Errorf("GET %s wrote read_shape %q (named %t), want %q: %s", row.target, shape, noted, row.shape, line)
		}
		if strings.Contains(line, " shape=") {
			t.Errorf("GET %s wrote a shape attribute beside read_shape: %s", row.target, line)
		}
	}
}
