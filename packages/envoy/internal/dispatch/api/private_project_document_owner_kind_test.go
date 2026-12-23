package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// otherKindPath is pattern with its {key} the key of the other kind of owner than the path names:
// under /issues the project's key with the slug of the project's own document, under /projects the
// issue's key with the slug of its spec. A document's ref_key is <issue or project>/<slug>
// (artifacts_ref_key), so the key and slug together spell the address of the other owner's
// document.
func (place documentPlace) otherKindPath(pattern string) string {
	swapped := place
	swapped.issue, swapped.project = place.project, place.issue
	swapped.issueSlug, swapped.documentSlug = place.documentSlug, place.issueSlug
	return swapped.path(pattern)
}

// otherKindInput is one request of a route: the version a {number} names, and the query or the body
// it sends.
type otherKindInput struct {
	name, number, query, body string
}

// otherKindInputs are the requests each caller sends a route: one the route takes, and where the
// route has one, a request it refuses for its input before it reads the document - version 0, a
// malformed body. A check that refused the key before the handler would answer that request with
// the missing document's 404, where a key that names nothing gets the refusal of the input, and so
// would tell the two keys apart. A read is also sent with include_deleted=x, a value these routes
// take.
func otherKindInputs(t *testing.T, route apiRoute, bearer bool) []otherKindInput {
	t.Helper()
	if route.Method == http.MethodGet {
		inputs := []otherKindInput{{name: "plainly", number: "1"}, {name: "with include_deleted=x", number: "1", query: "?include_deleted=x"}}
		if strings.Contains(route.Pattern, "{number}") {
			inputs = append(inputs, otherKindInput{name: "at version 0", number: "0"})
		}
		return inputs
	}
	return []otherKindInput{
		{name: "with a body it takes", number: "1", body: otherKindBody(t, route, bearer)},
		{name: "with a malformed body", number: "1", body: "{"},
	}
}

// otherKindBody is a body route's write takes, whatever the document holds, so each caller's write
// that reaches the document changes it: an edit appends a paragraph. A bearer's write names the
// session it acts for, or the route refuses it ACTOR_KIND before it reads the document.
func otherKindBody(t *testing.T, route apiRoute, bearer bool) string {
	t.Helper()
	body := cmp.Or(validBodies[route.Method+" "+route.Pattern], string(routeProbeBody(route)))
	if strings.HasSuffix(route.Pattern, "/edits") {
		body = `{"ops":[{"op":"insert","after":"end","markdown":"Written through the other kind of key."}]}`
	}
	if !bearer {
		return body
	}
	fields := map[string]any{}
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		t.Fatalf("%s: read the body %s: %v", route.Pattern, body, err)
	}
	fields["actor"] = map[string]any{"kind": "session", "id": actingSession}
	data, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("%s: write the body: %v", route.Pattern, err)
	}
	return string(data)
}

// documentState is the private project's two documents as their owner reads them, without the
// time each read was made at, and the rows a write to one of them stores: the project's artifact
// versions, its documents' updates and the events of the project, of its issues and of its
// documents.
func (rig *privateDocumentRig) documentState(t *testing.T) string {
	t.Helper()
	var state strings.Builder
	for _, path := range []string{
		rig.private.path("/api/v1/issues/{key}/artifacts/{slug}"), rig.private.path("/api/v1/issues/{key}/artifacts/{slug}/text"),
		rig.private.path("/api/v1/projects/{key}/artifacts/{slug}"), rig.private.path("/api/v1/projects/{key}/artifacts/{slug}/text"),
	} {
		read := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, brokerTestPerson)
		requireTaken(t, "read "+path, read, http.StatusOK)
		fmt.Fprintf(&state, "%s: %s\n", path, readTimeField.ReplaceAllString(read.Body.String(), ""))
	}
	var versions, updates, events int64
	if err := rig.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.project_key = $1),
		       (select count(*) from doc_updates u join artifacts a on a.id = u.artifact_id where a.project_key = $1),
		       (select count(*) from events e where e.project_key = $1
		          or e.issue_key in (select key from issues where project_key = $1)
		          or e.artifact_id in (select id from artifacts where project_key = $1))
	`, rig.private.project).Scan(&versions, &updates, &events); err != nil {
		t.Fatalf("count the rows stored for the private project's documents: %v", err)
	}
	fmt.Fprintf(&state, "artifact_versions: %d, doc_updates: %d, events: %d\n", versions, updates, events)
	return state.String()
}

// awaitHandbookAskOpened waits for the settlement that opens the ask of place's handbook
// (handbookQuestion): it runs after the write that made the document has answered, and it changes
// what the document's reads answer, so a read before it would differ from one after it with no
// request in between.
func (rig *privateDocumentRig) awaitHandbookAskOpened(t *testing.T, place documentPlace) {
	t.Helper()
	path := place.path("/api/v1/projects/{key}/artifacts/{slug}/text")
	testwait.Until(t, "the settlement that opens the ask of "+path, func() (string, bool) {
		read := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, brokerTestPerson)
		requireTaken(t, "read "+path, read, http.StatusOK)
		for _, ask := range decodeBody[struct {
			Asks []struct {
				BlockID string `json:"block_id"`
				State   string `json:"state"`
			} `json:"asks"`
		}](t, read).Asks {
			if ask.BlockID == handbookQuestion && ask.State != "" {
				return read.Body.String(), true
			}
		}
		return read.Body.String(), false
	})
}

// otherKindAnswers is what each route that reads or writes a document by its slug answers the
// unlisted person - at a browser, and by a personal token naming its session - for the request it
// takes, when its lookup finds the document by ref_key alone rather than among the documents of the
// owner its path names: a {key} of the other kind resolves no project at the document check
// (projectOfIssue, projectOfProject), which lets it through, and <key>/<slug> is the ref_key of the
// other owner's document. The project's owner gets the same. The test fails where a route of the
// table is not among the routes it walks.
var otherKindAnswers = map[string]string{
	"GET /api/v1/issues/{key}/artifacts/{slug}":                     "200 with the project document's row, versions and approval",
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":              "200 with the project document's blocks",
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                "200 with the project document's markdown and asks",
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":   "200 with that version of the project document",
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":              "200, the edit stored as the project document's next version",
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":           "201, a named version of the project document",
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   "200 with the issue's spec's row, versions and approval",
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            "200 with the spec's blocks",
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           "200 with the spec's id, project, slug, name, kind and latest version",
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              "200 with the spec's markdown",
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": "200 with that version of the spec",
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":            "200, the edit stored as the spec's next version",
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":         "201, a named version of the spec",
}

// notesSlug is the slug of the private issue's notes.md, a document of the issue that is not its
// spec.
const notesSlug = "notes-md"

// aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne is
// TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne's walk of routes,
// the composed routes: a route that
// reads or writes an issue's or a project's document by its slug (routeRow.DocumentOwner), given
// the other kind of owner's key - the private project's key under /issues, its issue's key under
// /projects - answers each caller exactly as for a key that names nothing, and leaves the private
// project's documents as they were. Under /projects that key is sent with the slug of the issue's
// spec and with that of a document of the issue that is not its spec (notesSlug), so a read that
// told a project's documents from an issue's by is_primary rather than by issue_key would fail. The
// owner is among the callers because such a key names no document of the kind of owner the path
// names, whoever reads it. The control is each document's own path: the unlisted person gets the
// missing answer, but for the existence-only residual (hiddenAnswerFault), and the owner's read
// gets the document.
func aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t *testing.T, routes []apiRoute) {
	rig := newPrivateDocumentRig(t, testServerOptions{})
	notes := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+rig.private.issue+"/artifacts",
		map[string]any{"name": "notes.md", "content": "# Notes\n\nThe notes of " + rig.private.issue + ".\n"}, brokerTestPerson)
	requireTaken(t, "upload "+rig.private.issue+"'s notes", notes, http.StatusCreated)
	if slug := decodeBody[struct {
		Artifact struct {
			Slug    string `json:"slug"`
			Primary bool   `json:"primary"`
		} `json:"artifact"`
	}](t, notes).Artifact; slug.Slug != notesSlug || slug.Primary {
		t.Fatalf("%s's notes have the slug %q and primary %v, want %q and not primary", rig.private.issue, slug.Slug, slug.Primary, notesSlug)
	}
	rig.awaitHandbookAskOpened(t, rig.private)
	denied := rig.deniedCallers(t)
	owner := documentCaller{name: "the project's owner at a browser", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", brokerTestPerson) }}
	callers := []struct {
		documentCaller
		bearer bool
	}{{denied[0], false}, {denied[1], true}, {owner, false}}
	as := missingPlace.as(rig.private, rig.private, "")
	walked := map[string]bool{}
	for _, route := range routes {
		if route.DocumentOwner == documentOwnerNone || !strings.Contains(route.Pattern, "{slug}") {
			continue
		}
		name := route.Method + " " + route.Pattern
		walked[name] = true
		if route.Method == http.MethodGet {
			if owned := rig.answer(owner, route.Method, rig.private.path(route.Pattern), "", ""); owned.Code != http.StatusOK {
				t.Errorf("%s: the owner's read of the private project's document by its own path answers %d %s, want 200",
					name, owned.Code, strings.TrimSpace(owned.Body.String()))
			}
		}
		notFound := rig.answer(denied[0], route.Method, missingPlace.path(route.Pattern), otherKindBody(t, route, false), "")
		for _, caller := range callers {
			for _, input := range otherKindInputs(t, route, caller.bearer) {
				private, missing := rig.private, missingPlace
				private.number, missing.number = input.number, input.number
				if caller.name != owner.name {
					own := rig.answer(caller.documentCaller, route.Method, private.path(route.Pattern)+input.query, input.body, "")
					answer := rig.answer(caller.documentCaller, route.Method, missing.path(route.Pattern)+input.query, input.body, "")
					if fault, _ := hiddenAnswerFault(own, answer, notFound, as, as, false); fault != "" {
						t.Errorf("%s %s by the document's own path, %s: the private project's document %s", name, input.name, caller.name, fault)
					}
				}
				issueSlugs := []string{rig.private.issueSlug}
				if strings.Contains(route.Pattern, "/projects/{key}") {
					issueSlugs = append(issueSlugs, notesSlug)
				}
				for _, slug := range issueSlugs {
					private.issueSlug, missing.issueSlug = slug, slug
					path := private.otherKindPath(route.Pattern) + input.query
					before := rig.documentState(t)
					hidden := rig.answer(caller.documentCaller, route.Method, path, input.body, "")
					answer := rig.answer(caller.documentCaller, route.Method, missing.otherKindPath(route.Pattern)+input.query, input.body, "")
					if differences := answerDifferences(hidden, answer, as); len(differences) > 0 {
						t.Errorf("%s %s at %s, %s: the private project's document %s (a lookup by ref_key alone answers %s)",
							name, input.name, path, caller.name, strings.Join(differences, "; "), cmp.Or(otherKindAnswers[name], "as a missing document"))
					}
					if after := rig.documentState(t); after != before {
						t.Errorf("%s %s at %s, %s: the request changed the private project's documents:\nbefore:\n%s\nafter:\n%s",
							name, input.name, path, caller.name, before, after)
					}
				}
			}
		}
	}
	for name := range otherKindAnswers {
		if !walked[name] {
			t.Errorf("%s: no route of the table reads or writes a document by this slug path", name)
		}
	}
}

// aSlugPathOfItsOwnKindReachesItsDocument is TestASlugPathOfItsOwnKindReachesItsDocument's walk of
// routes, the composed routes: every route that reads or writes an issue's or a
// project's document by its slug (routeRow.DocumentOwner) reaches the document its own path names,
// the issue's spec under /issues and the project's own document under /projects. The private
// project's owner and the person its access list names read and write the private project's, and
// each reader of the public project - those two, and the unlisted person at a browser and by their
// personal token - reads the public project's, which the unlisted person also writes at a browser.
// Each read answers 200 with the document's own sentence or id, or, for an answer that holds
// neither (its blocks), the answer the same read by the document's id gives, so an answer about
// another document does not pass; each write answers its route's success status.
func aSlugPathOfItsOwnKindReachesItsDocument(t *testing.T, routes []apiRoute) {
	rig := newPrivateDocumentRig(t, testServerOptions{})
	rig.awaitHandbookAskOpened(t, rig.private)
	rig.awaitHandbookAskOpened(t, rig.public)
	browser := func(login string) documentCaller {
		return documentCaller{name: login + " at a browser", present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", login) }}
	}
	token := mintPersonalToken(t, rig.handler, unlistedPerson, "the unlisted person's token", nil).Token
	byToken := documentCaller{name: unlistedPerson + " by a personal token", present: func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) }}
	specID := func(place documentPlace) string {
		t.Helper()
		read := dispatchRequest(t, rig.handler, http.MethodGet, place.path("/api/v1/issues/{key}/artifacts/{slug}"), nil, brokerTestPerson)
		requireTaken(t, "read "+place.issue+"'s spec", read, http.StatusOK)
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, read).ID
	}
	owners := []struct {
		place            documentPlace
		readers, writers []documentCaller
		specID           string
	}{
		{rig.private, []documentCaller{browser(brokerTestPerson), browser(listedPerson)}, []documentCaller{browser(brokerTestPerson), browser(listedPerson)}, specID(rig.private)},
		{rig.public, []documentCaller{browser(brokerTestPerson), browser(listedPerson), browser(unlistedPerson), byToken}, []documentCaller{browser(unlistedPerson)}, specID(rig.public)},
	}
	walked := 0
	for _, route := range routes {
		if route.DocumentOwner == documentOwnerNone || !strings.Contains(route.Pattern, "{slug}") || route.Method+" "+route.Pattern == premortemConvertRoute {
			continue
		}
		walked++
		name := route.Method + " " + route.Pattern
		for _, owner := range owners {
			path := owner.place.path(route.Pattern)
			sentence, id := "The handbook of "+owner.place.project+".", owner.place.document
			if strings.Contains(route.Pattern, "/issues/{key}") {
				sentence, id = "The spec of "+owner.place.project+".", owner.specID
			}
			if route.Method == http.MethodGet {
				_, after, _ := strings.Cut(route.Pattern, "{slug}")
				byID := owner.place
				byID.document = id
				for _, reader := range owner.readers {
					read := rig.answer(reader, route.Method, path, "", "")
					body := readTimeField.ReplaceAllString(read.Body.String(), "")
					same := rig.answer(reader, route.Method, byID.path("/api/v1/artifacts/{id}"+after), "", "")
					if read.Code != http.StatusOK || !strings.Contains(body, sentence) && !strings.Contains(body, id) &&
						(same.Code != http.StatusOK || body != readTimeField.ReplaceAllString(same.Body.String(), "")) {
						t.Errorf("%s at %s, %s: answers %d %.300s, want 200 with %q, its id %s or the read by that id", name, path, reader.name, read.Code, strings.TrimSpace(body), sentence, id)
					}
				}
				continue
			}
			for _, writer := range owner.writers {
				body := cmp.Or(validBodies[name], `{"ops":[{"op":"insert","after":"end","markdown":"A line by `+writer.name+`."}]}`)
				if written := rig.answer(writer, route.Method, path, body, ""); written.Code != route.Shape.Status {
					t.Errorf("%s at %s, %s: answers %d %s, want %d", name, path, writer.name, written.Code, strings.TrimSpace(written.Body.String()), route.Shape.Status)
				}
			}
		}
	}
	if walked != len(otherKindAnswers) {
		t.Errorf("walked %d routes that read or write a document by its slug, want the %d otherKindAnswers names", walked, len(otherKindAnswers))
	}
}
