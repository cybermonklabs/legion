package api

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

var readShapeField = regexp.MustCompile(` read_shape=("(?:[^"\\]|\\.)*"|[^ ]*)`)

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
		shape               string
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
<<<<<<< ours

var issueReadFamily = []string{
	"GET /api/v1/issues/{key}",
	"GET /api/v2/issues/{key}",
	"GET /api/v1/artifacts/{id}",
	"GET /api/v1/issues/{key}/artifacts/{slug}",
	"GET /api/v1/projects/{key}/artifacts/{slug}",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}",
	"GET /api/v2/artifacts/{id}",
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v1/projects/{key}/artifacts",
	"GET /api/v1/agents/{session_id}/artifacts",
	"GET /api/v2/issues/{key}/artifacts",
	"GET /api/v2/projects/{key}/artifacts",
	"GET /api/v2/agents/{session_id}/artifacts",
	"GET /api/v1/artifacts/{id}/versions/{number}",
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}",
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
	"GET /api/v2/artifacts/{id}/versions/{number}",
	"GET /api/v1/artifacts/{id}/text",
	"GET /api/v1/issues/{key}/artifacts/{slug}/text",
	"GET /api/v1/projects/{key}/artifacts/{slug}/text",
	"GET /api/v1/issues/{key}/summary",
	"GET /api/v1/issues/{key}/steps",
	"GET /api/v2/issues/{key}/steps",
	"GET /api/v1/issues/{key}/coverage",
	"GET /api/v2/issues/{key}/coverage",
}

type familyQueryMember struct {
	changesTheRead bool
	filter         bool
	send           string
	left           string
}

var familyQueryMembers = map[string]familyQueryMember{
	"include":             {changesTheRead: true},
	"include_deleted":     {changesTheRead: true, send: "true"},
	"exclude":             {changesTheRead: true},
	"blocks":              {changesTheRead: true, send: "true"},
	"download":            {changesTheRead: true, send: "true"},
	"limit":               {changesTheRead: true, send: "20"},
	"referenced_by_count": {changesTheRead: true, send: "none"},
	"issue":               {filter: true},
	"slug":                {filter: true},
	"unlinked":            {filter: true, send: "true"},
	"offset":              {left: "it moves the page, and a page of one size reads alike at every offset"},
	"as_of":               {left: "a route of kind asOfAnswers is read at a cut, whatever it declares"},
}

// Every route of R1's family that reads in more than one form - a route whose query declaration
// (routeRow.Query for /api/v2, routeShape.Params for /api/v1) holds a member that changes what it
// reads, or whose readEntry.AsOf is asOfAnswers - names its form on its access line, read through
// the server's own recorder: a request of each member it notes, sent alone in a form other than
// its default, writes a read_shape that names that member as readShape's rule spells it, never a
// filter's value, and a read at a cut writes as_of=set.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEveryMultiFormRouteNotesItsShape(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "FORMS")
	issue := createReferenceAPIIssue(t, handler, "FORMS")
	issueDocument := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "forms-notes.md", "# Forms notes\n\nThe issue's.\n").Artifact
	projectDocument := uploadDocument(t, handler, "/api/v1/projects/FORMS", "forms-handbook.md", "# Forms handbook\n\nThe project's.\n").Artifact
	upload := multipartRequest(t, handler, "/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "forms-brief.txt"},
		"forms-brief.txt", "text/plain", []byte("The session's brief.\n"), "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload the session's file: status=%d body=%s", upload.Code, upload.Body.String())
	}
	sessionFile := decodeBody[uploadedArtifact](t, upload).Artifact
	atTheCut := url.Values{asOfParameter: {cutText(databaseClock(t, database))}}.Encode()

	target := func(pattern string) (string, string) {
		owner, slug := []string{"{key}", issue.Key, "{id}", issueDocument.ID}, issueDocument.Slug
		switch {
		case strings.Contains(pattern, "/projects/{key}"):
			owner, slug = []string{"{key}", "FORMS"}, projectDocument.Slug
		case strings.Contains(pattern, "/agents/{session_id}"):
			owner, slug = []string{"{session_id}", agentSession}, sessionFile.Slug
		}
		return strings.NewReplacer(append(owner, "{slug}", slug, "{number}", "1")...).Replace(pattern), slug
	}

	routes := map[string]apiRoute{}
	for _, route := range (&server{deps: everyRouteDeps()}).routes() {
		routes[route.Method+" "+route.Pattern] = route
	}
	logged := captureLog(t)
	for _, name := range issueReadFamily {
		route, held := routes[name]
		if !held {
			t.Errorf("issueReadFamily names %s, which is no route of the server's table", name)
			continue
		}
		declared := route.Query
		if route.Version == apiV1 {
			declared = route.Shape.Params
		}
		schema, err := compileV2Query(declared)
		if err != nil {
			t.Errorf("%s: read its query declaration: %v", name, err)
			continue
		}
		path, slug := target(route.Pattern)
		type form struct{ query, noted, value string }
		var forms []form
		multiForm := route.Read.AsOf == asOfAnswers
		if multiForm {
			forms = append(forms, form{query: atTheCut, noted: asOfParameter + "=set"})
		}
		for _, field := range schema.fields {
			member, classed := familyQueryMembers[field.key]
			if !classed {
				t.Errorf("%s declares the query member %s, which familyQueryMembers does not class: say whether it changes what the route reads", name, field.key)
				continue
			}
			multiForm = multiForm || member.changesTheRead
			if member.left != "" {
				continue
			}
			sent, noted := member.send, ""
			switch {
			case member.filter:
				if sent == "" {
					sent = map[string]string{"issue": issue.Key, "slug": slug}[field.key]
				}
				noted = "set"
			case sent == "" && len(field.enum) > 0:
				sent = field.enum[0]
				noted = sent
			default:
				noted = sent
			}
			if sent == "" {
				t.Errorf("%s declares the query member %s, and the test has no value to send it with", name, field.key)
				continue
			}
			value := ""
			if member.filter {
				value = sent
			}
			forms = append(forms, form{query: url.Values{field.key: {sent}}.Encode(), noted: field.key + "=" + noted, value: value})
		}
		if !multiForm {
			continue
		}
		for _, form := range forms {
			request := path + "?" + form.query
			response := dispatchRequest(t, handler, http.MethodGet, request, nil, "alice")
			line := lastAccessLine(t, logged, route.Pattern)
			if response.Code != http.StatusOK {
				t.Errorf("%s: GET %s answered %d, want 200, so the form was not read: %s", name, request, response.Code, response.Body.String())
				continue
			}
			shape, noted := readShapeOf(t, line)
			if !noted {
				t.Errorf("%s read in the form %s writes an access line that names no read_shape: %s", name, form.query, line)
				continue
			}
			if !slices.Contains(strings.Split(shape, ";"), form.noted) {
				t.Errorf("%s read in the form %s writes read_shape %q, which does not name %s", name, form.query, shape, form.noted)
			}
			if form.value != "" && strings.Contains(shape, form.value) {
				t.Errorf("%s read in the form %s writes read_shape %q, which holds the filter's value %q", name, form.query, shape, form.value)
			}
		}
	}
}
||||||| base

var issueReadFamily = []string{
	"GET /api/v1/issues/{key}",
	"GET /api/v2/issues/{key}",
	"GET /api/v1/artifacts/{id}",
	"GET /api/v1/issues/{key}/artifacts/{slug}",
	"GET /api/v1/projects/{key}/artifacts/{slug}",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}",
	"GET /api/v2/artifacts/{id}",
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v1/projects/{key}/artifacts",
	"GET /api/v1/agents/{session_id}/artifacts",
	"GET /api/v2/issues/{key}/artifacts",
	"GET /api/v2/projects/{key}/artifacts",
	"GET /api/v2/agents/{session_id}/artifacts",
	"GET /api/v1/artifacts/{id}/versions/{number}",
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}",
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}",
	"GET /api/v1/agents/{session_id}/artifacts/{slug}/versions/{number}",
	"GET /api/v2/artifacts/{id}/versions/{number}",
	"GET /api/v1/artifacts/{id}/text",
	"GET /api/v1/issues/{key}/artifacts/{slug}/text",
	"GET /api/v1/projects/{key}/artifacts/{slug}/text",
	"GET /api/v1/issues/{key}/summary",
	"GET /api/v1/issues/{key}/steps",
	"GET /api/v2/issues/{key}/steps",
	"GET /api/v1/issues/{key}/coverage",
	"GET /api/v2/issues/{key}/coverage",
}

type familyQueryMember struct {
	changesTheRead bool
	filter         bool
	send           string
	left           string
}

var familyQueryMembers = map[string]familyQueryMember{
	"include":             {changesTheRead: true},
	"include_deleted":     {changesTheRead: true, send: "true"},
	"exclude":             {changesTheRead: true},
	"blocks":              {changesTheRead: true, send: "true"},
	"download":            {changesTheRead: true, send: "true"},
	"limit":               {changesTheRead: true, send: "20"},
	"referenced_by_count": {changesTheRead: true, send: "none"},
	"issue":               {filter: true},
	"slug":                {filter: true},
	"unlinked":            {filter: true, send: "true"},
	"offset":              {left: "it moves the page, and a page of one size reads alike at every offset"},
	"as_of":               {left: "a route of kind asOfAnswers is read at a cut, whatever it declares"},
}

// Every route of R1's family that reads in more than one form - a route whose query declaration
// (routeRow.Query for /api/v2, routeShape.Params for /api/v1) holds a member that changes what it
// reads, or whose readEntry.AsOf is asOfAnswers - names its form on its access line, read through
// the server's own recorder: a request of each member it notes, sent alone in a form other than
// its default, writes a read_shape that names that member as readShape's rule spells it, never a
// filter's value, and a read at a cut writes as_of=set.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestEveryMultiFormRouteNotesItsShape(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	createReferenceAPIProject(t, handler, "FORMS")
	issue := createReferenceAPIIssue(t, handler, "FORMS")
	issueDocument := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "forms-notes.md", "# Forms notes\n\nThe issue's.\n").Artifact
	projectDocument := uploadDocument(t, handler, "/api/v1/projects/FORMS", "forms-handbook.md", "# Forms handbook\n\nThe project's.\n").Artifact
	upload := multipartRequest(t, handler, "/api/v1/agents/"+agentSession+"/artifacts", map[string]string{"name": "forms-brief.txt"},
		"forms-brief.txt", "text/plain", []byte("The session's brief.\n"), "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload the session's file: status=%d body=%s", upload.Code, upload.Body.String())
	}
	sessionFile := decodeBody[uploadedArtifact](t, upload).Artifact
	atTheCut := url.Values{asOfParameter: {cutText(databaseClock(t, database))}}.Encode()

	target := func(pattern string) (string, string) {
		owner, slug := []string{"{key}", issue.Key, "{id}", issueDocument.ID}, issueDocument.Slug
		switch {
		case strings.Contains(pattern, "/projects/{key}"):
			owner, slug = []string{"{key}", "FORMS"}, projectDocument.Slug
		case strings.Contains(pattern, "/agents/{session_id}"):
			owner, slug = []string{"{session_id}", agentSession}, sessionFile.Slug
		}
		return strings.NewReplacer(append(owner, "{slug}", slug, "{number}", "1")...).Replace(pattern), slug
	}

	routes := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		routes[route.Method+" "+route.Pattern] = route
	}
	logged := captureLog(t)
	for _, name := range issueReadFamily {
		route, held := routes[name]
		if !held {
			t.Errorf("issueReadFamily names %s, which is no route of the server's table", name)
			continue
		}
		declared := route.Query
		if route.Version == apiV1 {
			declared = route.Shape.Params
		}
		schema, err := compileV2Query(declared)
		if err != nil {
			t.Errorf("%s: read its query declaration: %v", name, err)
			continue
		}
		path, slug := target(route.Pattern)
		type form struct{ query, noted, value string }
		var forms []form
		multiForm := route.Read.AsOf == asOfAnswers
		if multiForm {
			forms = append(forms, form{query: atTheCut, noted: asOfParameter + "=set"})
		}
		for _, field := range schema.fields {
			member, classed := familyQueryMembers[field.key]
			if !classed {
				t.Errorf("%s declares the query member %s, which familyQueryMembers does not class: say whether it changes what the route reads", name, field.key)
				continue
			}
			multiForm = multiForm || member.changesTheRead
			if member.left != "" {
				continue
			}
			sent, noted := member.send, ""
			switch {
			case member.filter:
				if sent == "" {
					sent = map[string]string{"issue": issue.Key, "slug": slug}[field.key]
				}
				noted = "set"
			case sent == "" && len(field.enum) > 0:
				sent = field.enum[0]
				noted = sent
			default:
				noted = sent
			}
			if sent == "" {
				t.Errorf("%s declares the query member %s, and the test has no value to send it with", name, field.key)
				continue
			}
			value := ""
			if member.filter {
				value = sent
			}
			forms = append(forms, form{query: url.Values{field.key: {sent}}.Encode(), noted: field.key + "=" + noted, value: value})
		}
		if !multiForm {
			continue
		}
		for _, form := range forms {
			request := path + "?" + form.query
			response := dispatchRequest(t, handler, http.MethodGet, request, nil, "alice")
			line := lastAccessLine(t, logged, route.Pattern)
			if response.Code != http.StatusOK {
				t.Errorf("%s: GET %s answered %d, want 200, so the form was not read: %s", name, request, response.Code, response.Body.String())
				continue
			}
			shape, noted := readShapeOf(t, line)
			if !noted {
				t.Errorf("%s read in the form %s writes an access line that names no read_shape: %s", name, form.query, line)
				continue
			}
			if !slices.Contains(strings.Split(shape, ";"), form.noted) {
				t.Errorf("%s read in the form %s writes read_shape %q, which does not name %s", name, form.query, shape, form.noted)
			}
			if form.value != "" && strings.Contains(shape, form.value) {
				t.Errorf("%s read in the form %s writes read_shape %q, which holds the filter's value %q", name, form.query, shape, form.value)
			}
		}
	}
}
=======
>>>>>>> theirs
