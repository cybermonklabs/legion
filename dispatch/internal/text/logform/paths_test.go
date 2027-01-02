package logform

import (
	"strings"
	"testing"
)

const document = "5d1c1f1e-7c55-4c31-9d1c-0c1a2b3c4d5e"

func TestAPathShowsNoNameOfItsRoute(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct{ pattern, path, want string }{
		"a document of an issue": {"/api/v1/issues/{key}/artifacts/{slug}/versions/{number}", "/api/v1/issues/ACME-1/artifacts/quillwort-plan/versions/3",
			"/api/v1/issues/ACME-1/artifacts/{slug}/versions/3"},
		"a slug of digits alone":                 {"/api/v1/projects/{key}/artifacts/{slug}", "/api/v1/projects/ACME/artifacts/2026", "/api/v1/projects/ACME/artifacts/{slug}"},
		"a slug that is a word of a route":       {"/api/v1/projects/{key}/artifacts/{slug}", "/api/v1/projects/ACME/artifacts/edits", "/api/v1/projects/ACME/artifacts/{slug}"},
		"an escaped slash in a slug":             {"/api/v1/projects/{key}/artifacts/{slug}", "/api/v1/projects/ACME/artifacts/quill%2Fwort", "/api/v1/projects/ACME/artifacts/{slug}"},
		"an id":                                  {"/api/v2/artifacts/{id}", "/api/v2/artifacts/" + document, "/api/v2/artifacts/" + document},
		"a name where an id belongs":             {"/api/v2/artifacts/{id}", "/api/v2/artifacts/quillwort-plan", "/api/v2/artifacts/{id}"},
		"a name where a key belongs":             {"/api/v1/issues/{key}", "/api/v1/issues/quillwort", "/api/v1/issues/{key}"},
		"a session":                              {"/api/v1/agents/{session_id}/artifacts/{slug}", "/api/v1/agents/ses_1/artifacts/quillwort", "/api/v1/agents/ses_1/artifacts/{slug}"},
		"a session that holds a path":            {"/api/v1/agents/{session_id}/messages", "/api/v1/agents/s1%2Fartifacts%2Fquillwort/messages", "/api/v1/agents/{session_id}/messages"},
		"a person":                               {"/api/v1/people/{login}/nodes", "/api/v1/people/alice@example.com/nodes", "/api/v1/people/{login}/nodes"},
		"a repository":                           {"/api/v1/pulls/{owner}/{repo}/{number}", "/api/v1/pulls/acme/quillwort/7", "/api/v1/pulls/{owner}/{repo}/7"},
		"a route of fixed words":                 {"/api/v1/issues", "/api/v1/issues", "/api/v1/issues"},
		"the paths beneath a route":              {"/api/github/rest/", "/api/github/rest/repos/acme/quillwort", "/api/github/rest/{path}"},
		"one path beneath a route":               {"/api/github/rest/", "/api/github/rest/quillwort", "/api/github/rest/{path}"},
		"a route of its trailing slash":          {"/api/github/rest/", "/api/github/rest/", "/api/github/rest/"},
		"a file of the dashboard's build":        {"/assets/", "/assets/index-BqX3_a-1.js", "/assets/index-BqX3_a-1.js"},
		"a path of another kind beneath assets":  {"/assets/", "/assets/quillwort/plan.js", "/assets/{path}"},
		"another file beneath assets":            {"/assets/", "/assets/quillwort-plan.md", "/assets/{path}"},
		"a built file's name beneath a route":    {"/api/github/rest/", "/api/github/rest/quillwort.js", "/api/github/rest/{path}"},
		"a route that ends in a wildcard":        {"/files/{path...}", "/files/quillwort/plan", "/files/{path}"},
		"a path of another shape than its route": {"/api/v1/issues/{key}", "/api/v1/issues/ACME-1/quillwort", "/{name}/{name}/{name}/{name}/{name}"},
	} {
		if got := Path(row.pattern, row.path); got != row.want {
			t.Errorf("%s: %s of %s is logged as %s, want %s", name, row.path, row.pattern, got, row.want)
		}
	}
}

func TestAPathIsFormedNoFurtherThanALineHolds(t *testing.T) {
	t.Parallel()
	if got := new(Words).Path(strings.Repeat("/a", 1<<20)); len(got) < 256 || len(got) > 2048 {
		t.Errorf("a path of 2 MiB is formed to %d bytes, want more than the 256 of a line's field and not much more", len(got))
	}
}

func TestAPathThatNoRouteServesShowsTheWordsOfTheRoutes(t *testing.T) {
	t.Parallel()
	words := WordsOf("/api/v1/issues/{key}/artifacts/{slug}/edits", "/api/v2/artifacts/{id}", "unmatched", "/api/v1/people/{login}/nodes",
		"/api/v2/documents/{id}", "/projects/{key}/documents/{slug}")
	for path, want := range map[string]string{
		"/api/v1/issues/ACME-1/artifacts/quillwort/edits": "/api/v1/issues/ACME-1/artifacts/{name}/edits",
		"/api/v1/issues/ACME-1/artifacts/edits/edits":     "/api/v1/issues/ACME-1/artifacts/{name}/edits",
		"/api/v2/artifacts/" + document + "/edits":        "/api/v2/artifacts/" + document + "/edits",
		"/api/v1/issues/ACME-1/quillwort":                 "/api/v1/issues/ACME-1/{name}",
		"/api/v1/people/ACME/nodes":                       "/api/v1/people/{name}/nodes",
		"/api/v1/issues/":                                 "/api/v1/issues/",
		"/issues/ACME-1/artifact/edits":                   "/issues/ACME-1/{name}/{name}",
		"/projects/ACME/documents/2026":                   "/projects/ACME/documents/{name}",
		"/projects/ACME/documents/" + document:            "/projects/ACME/documents/" + document,
		"/unmatched":                                      "/{name}",
		"":                                                "",
	} {
		if got := words.Path(path); got != want {
			t.Errorf("%s is logged as %s, want %s", path, got, want)
		}
	}
}
