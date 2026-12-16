// private_project_documents_test.go holds the documents of a private project to the one rule of
// who reads a project (access.Resolve): every route whose path names a document, by its id, by its
// issue's or its project's slug, as one of an issue's or a project's documents, or as the target of
// a mark, answers a document of a project its caller does not read as a document that does not
// exist, and so do the reads of the reference graph whose query names a document, a Define of a
// document and the document socket, which also closes once its person no longer reads the project.
// The project's owner and a person its access list names read it, a public project's document
// answers as before, and an agent credential reads what its person sees and its list covers: a
// broker token that lists the private project reads it, one that lists another project does not,
// and a personal token, which lists none, reads no private project.
package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	// listedPerson is a full member the private project's access list names.
	listedPerson = "carol@example.com"
	// unlistedPerson is a full member the private project's access list does not name.
	unlistedPerson = "bob"
	// missingDocument is a document id that no artifact holds.
	missingDocument = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	// missingComment is a comment id that no comment holds.
	missingComment = "3c1b2a90-8f7e-4d6c-9b5a-4e3f2d1c0b9a"
	// handbookQuestion is the id of the question block each project's handbook declares.
	handbookQuestion = "handbookq"
)

// documentPlace is one project's documents: the project, an issue of it and its spec's slug, and a
// document of the project itself, by its id and its slug.
type documentPlace struct {
	project, issue, issueSlug, document, documentSlug string
}

// missingPlace names an issue, a project and a document that no row holds.
var missingPlace = documentPlace{project: missingProject, issue: missingIssue, issueSlug: "spec", document: missingDocument, documentSlug: "handbook-md"}

// path is pattern with each wildcard filled from place: an {id} is the project's document, a {key}
// under /issues is the issue and under /projects the project, and a {slug} the issue's spec or the
// project's document, as the {key} it stands under names one or the other.
func (place documentPlace) path(pattern string) string {
	key, slug := place.project, place.documentSlug
	if strings.Contains(pattern, "/issues/{key}") {
		key, slug = place.issue, place.issueSlug
	}
	return strings.NewReplacer("{id}", place.document, "{key}", key, "{slug}", slug, "{block_id}", "b1",
		"{number}", "1", "{session_id}", "s1", "{point}", "x", "{kind}", "document").Replace(pattern)
}

// address is the dispatch:// address of the project's own document (documentPlace.document).
func (place documentPlace) address() string {
	return "dispatch://" + place.project + "/artifact/" + place.documentSlug
}

// missingAs reads an answer about missingPlace as the same answer about place: each id and key of
// missingPlace, and missingComment, written as place's, comment its document's comment.
func (place documentPlace) missingAs(comment string) *strings.Replacer {
	return strings.NewReplacer(missingDocument, place.document, missingComment, comment, missingIssue, place.issue,
		missingProject, place.project)
}

// privateDocumentRig is the private-project rig with a documentPlace in each of its projects,
// brokerTestPerson owning the private one, listedPerson on its access list and unlistedPerson
// off it.
type privateDocumentRig struct {
	*privateProjectRig
	private, public documentPlace
}

func newPrivateDocumentRig(t *testing.T, serving testServerOptions) *privateDocumentRig {
	t.Helper()
	rig := &privateDocumentRig{privateProjectRig: newPrivateProjectRig(t, serving)}
	rig.public = rig.place(t, brokerTestProject)
	rig.private = rig.place(t, privateTestProject)
	seedMember(t, rig.database, rig.deps, unlistedPerson, "full", "")
	seedMember(t, rig.database, rig.deps, listedPerson, "full", privateTestProject)
	rig.makePrivate(t)
	return rig
}

// place files an issue with a spec in project and writes a document of the project itself, which
// declares a question block (handbookQuestion).
func (rig *privateDocumentRig) place(t *testing.T, project string) documentPlace {
	t.Helper()
	key := rig.issue(t, project, "The documents of "+project, map[string]any{"spec": "# Spec\n\nThe spec of " + project + ".\n"})
	issue := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+key, nil, brokerTestPerson)
	requireTaken(t, "read "+key, issue, http.StatusOK)
	spec := dispatchRequest(t, rig.handler, http.MethodGet,
		"/api/v1/artifacts/"+decodeBody[struct {
			PrimaryArtifactID string `json:"primary_artifact_id"`
		}](t, issue).PrimaryArtifactID, nil, brokerTestPerson)
	requireTaken(t, "read "+key+"'s spec", spec, http.StatusOK)
	document := createProjectDocument(t, rig.handler, project, "handbook.md", "# Handbook\n\nThe handbook of "+project+".\n\n:::ask{#"+
		handbookQuestion+" urgency=\"med\" multiple=\"false\"}\nIs the handbook of "+project+" current?\n\n- Yes: It is.\n- No: It is not.\n:::\n")
	return documentPlace{project: project, issue: key, issueSlug: decodeBody[struct {
		Slug string `json:"slug"`
	}](t, spec).Slug, document: document.ID, documentSlug: document.Slug}
}

// namesADocument reports whether route's path names documents: an {id} the prefix layer reads as
// an artifact, anything under /artifacts/{id}, the documents of an issue or of a project, or the
// target of a mark, which is a document where the path's {kind} is one.
func namesADocument(route apiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "artifact" || strings.Contains(route.Pattern, "/artifacts/{id}") ||
		strings.Contains(route.Pattern, "/issues/{key}/artifacts") || strings.Contains(route.Pattern, "/projects/{key}/artifacts") ||
		strings.Contains(route.Pattern, "/marks/{kind}/{id}")
}

// hiddenDocumentCode is the not-found code route answers for documents of a project its caller does
// not read: the document's, as the route answers an id or a slug that names none, and the issue's or
// the project's for the documents of an issue or of a project. An upload to an issue at /api/v1 is
// refused as an upload to an issue that does not exist, 404 NOT_FOUND (refuseUploadToAClosedIssue).
func hiddenDocumentCode(route apiRoute) apicode.Code {
	switch {
	case route.Method+" "+route.Pattern == issueUploadRoute:
		return apicode.NotFound
	case route.IDs != nil && route.IDs.Kind == "artifact" || strings.Contains(route.Pattern, "/artifacts/{id}"),
		strings.Contains(route.Pattern, "{slug}"), strings.Contains(route.Pattern, "/marks/{kind}/{id}"):
		if route.IDs != nil && !route.IDs.NotFound.IsZero() {
			return route.IDs.NotFound
		}
		return apicode.ArtifactNotFound
	case strings.Contains(route.Pattern, "/issues/{key}"):
		return apicode.IssueNotFound
	}
	return apicode.ProjectNotFound
}

// probeAs is route's request at path from login's browser: the probe body of a write
// (routeProbeBody) and a well-formed Idempotency-Key no other probe sends, so a row that reaches its
// keyed layer claims it rather than refuse it as a key another probe used.
func probeAs(t *testing.T, route apiRoute, path, login string) *http.Request {
	t.Helper()
	var body any
	if route.Method != http.MethodGet {
		body = json.RawMessage(routeProbeBody(route))
	}
	request := newDispatchRequest(t, route.Method, path, body, login)
	request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("document-probe-%d", documentProbes.Add(1)))
	return request
}

// documentProbes numbers the probes probeAs sends.
var documentProbes atomic.Int64

// isHiddenAnswer says whether response is the answer route gives a document its caller does not
// read: the route's not-found (hiddenDocumentCode), and for GET /api/v1/issues/{key}/artifacts, which
// answers an issue that does not exist 200 [], that empty list.
func isHiddenAnswer(route apiRoute, response *httptest.ResponseRecorder) bool {
	if route.Method+" "+route.Pattern == "GET /api/v1/issues/{key}/artifacts" {
		return response.Code == http.StatusOK && strings.TrimSpace(response.Body.String()) == "[]"
	}
	code, status, _ := codePair(route.Version, hiddenDocumentCode(route))
	return response.Code == status && gateRefusalOf(response).Code == code
}

// documentCheckFaults walks every route of routes that names a document (namesADocument) through
// the chain serve builds for it, the route's handler replaced by a counter, and names each way the
// chain lets a document of a project its caller does not read through: the unlisted person's
// request for the private project's document runs the handler or answers anything but the route's
// not-found, or, on a route of bodyCheckedFirst, runs the handler other than once with the request
// marked hidden (hiddenDocumentRefusal); or a request of the owner, of the listed person, or of the
// unlisted person for the public project's document is refused as one or marked. A GET those three
// make runs its handler once. It answers the routes it walked, each as "<method> <pattern>".
func (rig *privateDocumentRig) documentCheckFaults(t *testing.T, routes []apiRoute, serve func(apiRoute) http.Handler) (faults, walked []string) {
	t.Helper()
	for _, route := range routes {
		if !namesADocument(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		walked = append(walked, name)
		ran, marked := 0, false
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			ran++
			marked = hiddenDocumentRefusal(r) != nil
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.Handle(name, serve(route))
		send := func(place documentPlace, login string) *httptest.ResponseRecorder {
			ran, marked = 0, false
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, probeAs(t, route, place.path(route.Pattern), login))
			return response
		}
		hidden := send(rig.private, unlistedPerson)
		switch {
		case bodyCheckedFirst[name] && (ran != 1 || !marked):
			faults = append(faults, fmt.Sprintf("%s: the unlisted person's request for the private project's document ran the handler %d times, marked hidden %t, want once and marked",
				name, ran, marked))
		case !bodyCheckedFirst[name] && (ran != 0 || !isHiddenAnswer(route, hidden)):
			faults = append(faults, fmt.Sprintf("%s: the unlisted person's request for the private project's document ran the handler %d times and answered %d %s, want %s and no handler",
				name, ran, hidden.Code, strings.TrimSpace(hidden.Body.String()), hiddenDocumentCode(route).Name()))
		}
		for _, reader := range []struct {
			who   string
			place documentPlace
			login string
		}{
			{"the private project's owner", rig.private, brokerTestPerson},
			{"the person its access list names", rig.private, listedPerson},
			{"the unlisted person, for the public project's document,", rig.public, unlistedPerson},
		} {
			response := send(reader.place, reader.login)
			switch {
			case isHiddenAnswer(route, response) && ran == 0, marked:
				faults = append(faults, name+": "+reader.who+" is refused "+strings.TrimSpace(response.Body.String()))
			case route.Method == http.MethodGet && ran != 1:
				faults = append(faults, fmt.Sprintf("%s: %s's read ran the handler %d times and answered %d %s, want once",
					name, reader.who, ran, response.Code, strings.TrimSpace(response.Body.String())))
			}
		}
	}
	return faults, walked
}

// TestEveryRouteThatNamesADocumentHoldsItToItsProject walks every route of the table, test hooks
// in, whose path names a document (namesADocument), through the chain register builds for it
// (routeHandler) with its handler replaced by a counter (documentCheckFaults). A route added under
// /artifacts/{id}, with an artifact {id}, or among an issue's or a project's documents is in the
// walk without any list naming it. The control walks the same routes with the handler mounted bare,
// which lets every request through, and must fault on each route.
func TestEveryRouteThatNamesADocumentHoldsItToItsProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{testHooks: true})
	table := readOnlyTable()
	faults, walked := rig.documentCheckFaults(t, table, func(route apiRoute) http.Handler { return rig.served.routeHandler(route) })
	for _, fault := range faults {
		t.Error(fault)
	}
	for _, named := range []string{
		"GET /api/v1/artifacts/{id}", "GET /api/v1/artifacts/{id}/text", "GET /api/v2/artifacts/{id}/versions",
		"GET /api/v1/artifacts/{id}/versions/{number}", "GET /api/v1/artifacts/{id}/changes", "GET /api/v1/artifacts/{id}/comments",
		"POST /api/v1/artifacts/{id}/comments", "POST /api/v1/artifacts/{id}/edits", "POST /api/v1/artifacts/{id}/versions",
		"DELETE /api/v1/artifacts/{id}", "POST /api/v2/artifacts/{id}/restores", "GET /api/v1/me/documents/{id}/read",
		"GET /api/v1/issues/{key}/artifacts/{slug}/text", "POST /api/v1/projects/{key}/artifacts", "GET /api/v2/issues/{key}/artifacts",
		"GET /api/v2/me/marks/{kind}/{id}", "PATCH /api/v2/me/marks/{kind}/{id}",
	} {
		if !slices.Contains(walked, named) {
			t.Errorf("the walk did not take %s, which names a document", named)
		}
	}
	t.Logf("walked %d routes that name a document", len(walked))

	t.Run("control: a chain without the check lets the unlisted person through on every route", func(t *testing.T) {
		bare, bareWalked := rig.documentCheckFaults(t, table, func(route apiRoute) http.Handler { return route.Handler })
		hidden := 0
		for _, fault := range bare {
			if strings.Contains(fault, "the unlisted person's request for the private project's document ran the handler 1 times") {
				hidden++
			}
		}
		if len(bareWalked) != len(walked) || hidden != len(walked) {
			t.Fatalf("the bare walk took %d routes and faulted the unlisted person's request on %d, want all %d", len(bareWalked), hidden, len(walked))
		}
	})
}

// TestAPrivateProjectsDocumentAnswersAsAMissingOne: each GET of the table that names a document,
// test hooks out, answers the unlisted person's read of the private project's document exactly as
// it answers a read of a document, an issue or a project that does not exist: the status, every
// header and the body, once the missing target is read as the private one in them
// (answerDifferences). A route whose path names the document by its id is read with the id in
// each spelling Postgres reads as that id (documentIDSpellings), so no spelling tells a private
// document from a missing one.
func TestAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	compared := 0
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet || !namesADocument(route) {
			continue
		}
		spellings := documentIDSpellings
		if !strings.Contains(route.Pattern, "{id}") {
			spellings = documentIDSpellings[:1]
		}
		for _, spelling := range spellings {
			compared++
			name := route.Method + " " + route.Pattern + ", the id in " + spelling.name
			private, missing := rig.private, missingPlace
			private.document, missing.document = spelling.spell(rig.private.document), spelling.spell(missingDocument)
			hidden := dispatchRequest(t, rig.handler, route.Method, private.path(route.Pattern), nil, unlistedPerson)
			answer := dispatchRequest(t, rig.handler, route.Method, missing.path(route.Pattern), nil, unlistedPerson)
			as := strings.NewReplacer(missing.document, private.document, missingDocument, rig.private.document,
				missingIssue, rig.private.issue, missingProject, rig.private.project)
			for _, difference := range answerDifferences(hidden, answer, as) {
				t.Errorf("%s: the private project's document %s", name, difference)
			}
		}
	}
	if compared == 0 {
		t.Fatal("compared no GET route that names a document")
	}
	t.Logf("compared %d GET reads of routes that name a document", compared)
}

// documentIDSpellings are the spellings of one document id a path may carry, each of which Postgres
// reads as that id: the canonical one first, then upper case and a hyphen after every four digits
// (hyphenatedEveryFour), which Go's uuid parser does not read.
var documentIDSpellings = []struct {
	name  string
	spell func(string) string
}{
	{"its canonical spelling", func(id string) string { return id }},
	{"upper case", strings.ToUpper},
	{"a hyphen after every four digits", hyphenatedEveryFour},
}

// TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOne: each write of the table that names a
// document, test hooks out, answers the unlisted person's write to the private project's document,
// with the write's probe body and an Idempotency-Key, exactly as the same write to a document, an
// issue or a project that does not exist (answerDifferences): every layer around the handler - the
// body's decoder, the gates and the keyed layer - answers the two alike, and so does the handler
// of a route of bodyCheckedFirst, which refuses the probe body first. Each of those is sent a body
// its handler takes too (bodyCheckedFirstBodies), so its read of the document answers as a missing
// document's.
func TestAWriteToAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	compared := 0
	for index, route := range (&server{}).routes() {
		if route.Method == http.MethodGet || !namesADocument(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		bodies := []json.RawMessage{json.RawMessage(routeProbeBody(route))}
		if taken, ok := bodyCheckedFirstBodies[name]; ok {
			bodies = append(bodies, json.RawMessage(taken))
		}
		spellings := documentIDSpellings
		if !strings.Contains(route.Pattern, "{id}") {
			spellings = documentIDSpellings[:1]
		}
		for sent, body := range bodies {
			for spelled, spelling := range spellings {
				compared++
				private, missing := rig.private, missingPlace
				private.document, missing.document = spelling.spell(rig.private.document), spelling.spell(missingDocument)
				send := func(place documentPlace, key string) *httptest.ResponseRecorder {
					request := newDispatchRequest(t, route.Method, place.path(route.Pattern), body, unlistedPerson)
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
					response := httptest.NewRecorder()
					rig.handler.ServeHTTP(response, request)
					return response
				}
				hiddenKey, missingKey := fmt.Sprintf("hidden-write-%d-%d-%d", index, sent, spelled), fmt.Sprintf("missing-write-%d-%d-%d", index, sent, spelled)
				hidden, answer := send(private, hiddenKey), send(missing, missingKey)
				as := strings.NewReplacer(missingKey, hiddenKey, missing.document, private.document, missingDocument, rig.private.document,
					missingIssue, rig.private.issue, missingProject, rig.private.project)
				for _, difference := range answerDifferences(hidden, answer, as) {
					t.Errorf("%s with %s, the id in %s: the private project's document %s", name, body, spelling.name, difference)
				}
			}
		}
	}
	if compared == 0 {
		t.Fatal("compared no write that names a document")
	}
	t.Logf("compared %d writes that name a document", compared)
}

// bodyCheckedFirstBodies is a body each route of bodyCheckedFirst takes, where its probe body is one
// its handler refuses before it reads the document.
var bodyCheckedFirstBodies = map[string]string{
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":           `{"text_sha256":"0000"}`,
	"POST /api/v1/artifacts/{id}/versions":                         `{"summary":"A named version"}`,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": `{"prevented_by":[],"dry_run":true}`,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":          `{"summary":"A named version"}`,
	"PUT /api/v1/me/documents/{id}/read":                           `{"version":1}`,
	"POST /api/v1/projects/{key}/artifacts":                        `{"name":"notes.md","content":"# Notes\n"}`,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":        `{"summary":"A named version"}`,
}

// answerDifferences names each way hidden, the answer for a document of a private project, differs
// from missing, the answer for one that does not exist, once private reads the missing targets as
// the private ones: the status, the body and every header. The time a read was made at (as_of)
// differs between any two reads, so the body is compared without it. The ETag is compared where the
// two bodies are the same bytes, since it is a hash of the body. None is one answer.
func answerDifferences(hidden, missing *httptest.ResponseRecorder, private *strings.Replacer) []string {
	var differences []string
	hiddenBody, missingBody := readTimeField.ReplaceAllString(hidden.Body.String(), ""), readTimeField.ReplaceAllString(missing.Body.String(), "")
	if hidden.Code != missing.Code || hiddenBody != private.Replace(missingBody) {
		differences = append(differences, fmt.Sprintf("answers %d %s, and a missing one %d %s, want one answer",
			hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String())))
	}
	sameBody := hidden.Body.String() == missing.Body.String()
	keys := map[string]bool{}
	for key := range hidden.Header() {
		keys[key] = true
	}
	for key := range missing.Header() {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if key == "Etag" && !sameBody {
			continue
		}
		got, want := strings.Join(hidden.Header().Values(key), ", "), private.Replace(strings.Join(missing.Header().Values(key), ", "))
		if got != want {
			differences = append(differences, fmt.Sprintf("answers the header %s %q, and a missing one %q, want one answer", key, got, want))
		}
	}
	return differences
}

// readTimeField is the time a read was made at, as a list of asks answers it.
var readTimeField = regexp.MustCompile(`"as_of":"[^"]*"`)

// graphDocumentReads are the reads of the reference graph whose query names a document: by its
// address ({document}), a block of it ({block}), the address of an issue's spec ({spec}), its id
// ({id}), or a comment on it ({comment}), whose text belongs to it.
var graphDocumentReads = []string{
	"/api/v1/references?to={document}",
	"/api/v1/references?from={document}",
	"/api/v1/references?to={block}",
	"/api/v1/references?from={spec}",
	"/api/v2/references?to={document}",
	"/api/v2/references?from={block}",
	"/api/v1/reference-targets?ref={document}&ref={block}&ref={spec}",
	"/api/v2/reference-targets?ref={document}&ref={block}",
	"/api/v1/block-links?from={document}&to={spec}",
	"/api/v2/block-links?from={spec}&to={document}",
	"/api/v1/references/questions?kind=artifact&id={id}",
	"/api/v1/references/questions?kind=comment&id={comment}",
	"/api/v2/asks?source=artifact:{id}",
	"/api/v2/asks?source=comment:{comment}",
}

// TestAGraphReadOfAPrivateProjectsDocumentAnswersAsAMissingOne: each read of the reference graph
// whose query names a document (graphDocumentReads) answers the unlisted person, at a browser and
// by a personal token, a private project's document exactly as it answers a document that does not
// exist (answerDifferences). The owner and the listed person read the private project's document,
// and the unlisted person reads the public project's, each with an answer that is not a missing
// document's.
func TestAGraphReadOfAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)
	commentOn := func(place documentPlace) string {
		t.Helper()
		written := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+place.document+"/comments",
			map[string]any{"body": "A note on the handbook of " + place.project + "."}, brokerTestPerson)
		requireTaken(t, "comment on "+place.project+"'s handbook", written, http.StatusCreated)
		return decodeBody[model.Comment](t, written).ID
	}
	comments := map[string]string{rig.private.project: commentOn(rig.private), rig.public.project: commentOn(rig.public),
		missingPlace.project: missingComment}
	target := func(place documentPlace, pattern string) string {
		return strings.NewReplacer(
			"{document}", url.QueryEscape(place.address()),
			"{block}", url.QueryEscape(place.address()+"#b-"+handbookQuestion),
			"{spec}", url.QueryEscape("dispatch://"+place.issue+"/spec"),
			"{id}", place.document,
			"{comment}", comments[place.project],
		).Replace(pattern)
	}
	unlistedToken := mintPersonalToken(t, rig.handler, unlistedPerson, "graph reads", nil).Token
	for _, pattern := range graphDocumentReads {
		for _, caller := range []struct {
			name string
			send func(path string) *httptest.ResponseRecorder
		}{
			{"the unlisted person", func(path string) *httptest.ResponseRecorder {
				return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, unlistedPerson)
			}},
			{"the unlisted person's personal token", func(path string) *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, http.MethodGet, path, nil, unlistedToken)
			}},
		} {
			hidden, missing := caller.send(target(rig.private, pattern)), caller.send(target(missingPlace, pattern))
			for _, difference := range answerDifferences(hidden, missing, rig.private.missingAs(comments[rig.private.project])) {
				t.Errorf("GET %s, %s: the private project's document %s", pattern, caller.name, difference)
			}
		}
		missing := dispatchRequest(t, rig.handler, http.MethodGet, target(missingPlace, pattern), nil, unlistedPerson)
		missingBody := readTimeField.ReplaceAllString(missing.Body.String(), "")
		for _, reader := range []struct {
			who   string
			place documentPlace
			login string
		}{
			{"the private project's owner", rig.private, brokerTestPerson},
			{"the person its access list names", rig.private, listedPerson},
			{"the unlisted person, for the public project's document,", rig.public, unlistedPerson},
		} {
			read := dispatchRequest(t, rig.handler, http.MethodGet, target(reader.place, pattern), nil, reader.login)
			if read.Code == missing.Code && readTimeField.ReplaceAllString(read.Body.String(), "") ==
				reader.place.missingAs(comments[reader.place.project]).Replace(missingBody) {
				t.Errorf("GET %s: %s is answered as for a missing document: %d %s", pattern, reader.who, read.Code, strings.TrimSpace(read.Body.String()))
			}
		}
	}
}

// TestAQuestionMapTagAnswersAsAMissingDocumentOnceItsReaderLeavesTheProject: a reader's sealed ETag
// of a document's question map answers 304 while they read the document's project, and once they no
// longer do the same If-None-Match is answered exactly as the read of a document that does not exist
// (answerDifferences), with no 304. The listed person is taken off the private project's list,
// which also moves the project's revision every tag of its documents seals; the unlisted person,
// a full member who reads the public project, is made a restricted member, which moves no revision,
// so the owner's tag of the public project's document still answers 304 after it and the refusal
// is the check of the project's rule alone.
func TestAQuestionMapTagAnswersAsAMissingDocumentOnceItsReaderLeavesTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	awaitSettled(t, rig.database, rig.private.document, rig.public.document)
	questions := func(document, login, tag string) *httptest.ResponseRecorder {
		request := newDispatchRequest(t, http.MethodGet, "/api/v1/references/questions?kind=artifact&id="+document, nil, login)
		if tag != "" {
			request.Header.Set("If-None-Match", tag)
		}
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	tagOf := func(place documentPlace, login string) string {
		t.Helper()
		read := questions(place.document, login, "")
		tag := read.Header().Get("ETag")
		if read.Code != http.StatusOK || tag == "" {
			t.Fatalf("%s reads %s's document's question map %d with ETag %q, want 200 and a tag", login, place.project, read.Code, tag)
		}
		if again := questions(place.document, login, tag); again.Code != http.StatusNotModified {
			t.Fatalf("%s's tag of %s's document answers %d, want 304", login, place.project, again.Code)
		}
		return tag
	}
	listedTag, unlistedTag, ownerTag := tagOf(rig.private, listedPerson), tagOf(rig.public, unlistedPerson), tagOf(rig.public, brokerTestPerson)
	accessWrite(t, rig.database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson,
			model.Actor{Kind: "user", ID: brokerTestPerson})
		return err
	})
	seedMember(t, rig.database, rig.deps, unlistedPerson, "restricted", "")
	if owned := questions(rig.public.document, brokerTestPerson, ownerTag); owned.Code != http.StatusNotModified {
		t.Fatalf("the owner's tag of the public project's document answers %d after the unlisted person is made restricted, want 304", owned.Code)
	}
	for _, reader := range []struct {
		who, login, tag string
		place           documentPlace
	}{
		{"the person taken off the private project's list", listedPerson, listedTag, rig.private},
		{"the person made a restricted member", unlistedPerson, unlistedTag, rig.public},
	} {
		hidden, missing := questions(reader.place.document, reader.login, reader.tag), questions(missingDocument, reader.login, reader.tag)
		for _, difference := range answerDifferences(hidden, missing, reader.place.missingAs(missingComment)) {
			t.Errorf("%s's tag of %s's document's question map: %s", reader.who, reader.place.project, difference)
		}
	}
}

// TestAMarkOfAPrivateProjectsDocumentAnswersAsAMissingDocument: PATCH /api/v2/me/marks, whose body
// names each mark's target, answers the unlisted person's mark of a private project's document,
// alone or after a mark it may write, exactly as the mark of a document that does not exist, and
// writes no mark of it; the owner and the listed person mark it.
func TestAMarkOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	marks := func(documents ...string) map[string]any {
		items := []map[string]any{}
		for _, document := range documents {
			items = append(items, map[string]any{"kind": "document", "id": document, "read_version": 1})
		}
		return map[string]any{"items": items}
	}
	for _, order := range []struct {
		name            string
		hidden, missing map[string]any
	}{
		{"alone", marks(rig.private.document), marks(missingDocument)},
		{"after the public project's document", marks(rig.public.document, rig.private.document), marks(rig.public.document, missingDocument)},
		{"in upper case", marks(strings.ToUpper(rig.private.document)), marks(strings.ToUpper(missingDocument))},
		{"with a hyphen after every four digits", marks(hyphenatedEveryFour(rig.private.document)), marks(hyphenatedEveryFour(missingDocument))},
	} {
		hidden := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", order.hidden, unlistedPerson)
		missing := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", order.missing, unlistedPerson)
		for _, difference := range answerDifferences(hidden, missing, rig.private.missingAs(missingComment)) {
			t.Errorf("PATCH /api/v2/me/marks naming the private project's document %s: %s", order.name, difference)
		}
	}
	if written := countRows(t, rig.database, `select count(*) from user_document_reads where artifact_id = $1::uuid`, rig.private.document); written != 0 {
		t.Errorf("the refused marks wrote %d read marks of the private project's document, want none", written)
	}
	for _, login := range []string{brokerTestPerson, listedPerson} {
		marked := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", marks(rig.private.document), login)
		requireTaken(t, login+" marks the private project's document", marked, http.StatusOK)
	}
}

// TestADefineOfAPrivateProjectsDocumentAnswersAsAMissingDocument: a Define of words in a document,
// named by its id, answers the unlisted person a private project's document exactly as a document
// that does not exist, before any model call, at both versions; the owner's Define of it is not
// refused as one.
func TestADefineOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	stand := modeltest.New(t)
	rig := newPrivateDocumentRig(t, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	define := func(path, document, login string) *httptest.ResponseRecorder {
		return dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{"document": document, "words": []string{"handbook"}}, login)
	}
	for _, path := range []string{"/api/v1/definitions", "/api/v2/definitions"} {
		before := len(stand.Requests())
		hidden, missing := define(path, rig.private.document, unlistedPerson), define(path, missingDocument, unlistedPerson)
		for _, difference := range answerDifferences(hidden, missing, rig.private.missingAs(missingComment)) {
			t.Errorf("POST %s of the private project's document: %s", path, difference)
		}
		if asked := len(stand.Requests()) - before; asked != 0 {
			t.Errorf("POST %s of the private project's document asked the model %d times, want none", path, asked)
		}
		if owned := define(path, rig.private.document, brokerTestPerson); owned.Code == missing.Code && owned.Body.String() == rig.private.missingAs(missingComment).Replace(missing.Body.String()) {
			t.Errorf("POST %s: the owner's Define of the private project's document is answered as for a missing one: %d %s", path, owned.Code, owned.Body.String())
		}
	}
}

// TestAnOpenDocumentSocketClosesOnceItsPersonNoLongerReadsTheProject: the document socket's
// heartbeat holds the socket to the rule it opened by. A person taken off the private project's
// access list, and a person whose project is made private, lose their open sockets at the first
// heartbeat after, closed as a socket whose sign-in no longer resolves is closed: with no close
// frame. The owner's socket stays open through that heartbeat and the ones after it. The heartbeats
// are on the server's clock, a fake the test moves one heartbeat at a time (driveHeartbeats).
func TestAnOpenDocumentSocketClosesOnceItsPersonNoLongerReadsTheProject(t *testing.T) {
	t.Parallel()
	const heartbeat = 250 * time.Millisecond
	fake := clocktest.New(time.Now())
	opened := fake.Now()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true, clock: fake, streamHeartbeat: heartbeat})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	version := strconv.Itoa(pmdoc.SchemaVersion())
	open := func(login, room string) *docstest.Peer {
		t.Helper()
		peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+room+"?schema_version="+version,
			http.Header{"X-Dispatch-User": {login}}, room, crdt.New())
		if _, err := peer.AwaitAuthentication(t, version); err != nil {
			t.Fatalf("authenticate %s's socket of %s: %v", login, room, err)
		}
		return peer
	}
	listed := open(listedPerson, rig.private.document)
	public := open(unlistedPerson, rig.public.document)
	owner := open(brokerTestPerson, rig.private.document)
	next := driveHeartbeats(t, fake, opened.Add(heartbeat), 2, heartbeat, 3)
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "take the listed person off the private project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(context.Background(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, listedPerson, by)
		return err
	})
	accessWrite(t, rig.database, "make the public project private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.deps.Events, brokerTestProject, model.ProjectPrivate, by)
		return err
	})
	for _, peer := range []*docstest.Peer{listed, public, owner} {
		select {
		case <-peer.Ended:
			t.Fatal("a socket closed before the heartbeat after its person's access changed")
		default:
		}
	}
	fake.Set(next)
	for _, closing := range []struct {
		what string
		peer *docstest.Peer
	}{
		{"the socket of the person taken off the private project's list", listed},
		{"the unlisted person's socket of the project made private", public},
	} {
		select {
		case <-closing.peer.Ended:
		case <-time.After(10 * time.Second):
			t.Fatalf("%s stayed open past the heartbeat after its person stopped reading the project", closing.what)
		}
		dropped, err := closing.peer.DroppedWithoutCloseFrame()
		if code := closing.peer.CloseFrame(); code != 0 || !dropped {
			t.Errorf("%s closed with a close frame of %d (its last read: %v), want none, as a sign-in that no longer resolves closes it", closing.what, code, err)
		}
	}
	driveHeartbeats(t, fake, next.Add(heartbeat), 2, heartbeat, 1)
	select {
	case <-owner.Ended:
		t.Fatal("the owner's socket closed, though the owner reads the project")
	default:
	}
}

// TestABlockPrefixOfAPrivateProjectsDocumentAnswersAsAMissingDocument: a block written as the
// prefix of a block id (8 hex digits and more, which the prefix layer looks up among the document's
// blocks) on a private project's document answers the unlisted person exactly as the same block
// prefix on a document that does not exist (answerDifferences), at each block read and at the
// block's keep, sent with no body and with one, and with the document's id in each spelling
// Postgres reads as that id, so the prefix layer's lookup of the document's blocks tells that
// person nothing of the document.
func TestABlockPrefixOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	const blockPrefix = "0123abcd"
	for _, spelling := range documentIDSpellings {
		private, missing := rig.private, missingPlace
		private.document, missing.document = spelling.spell(rig.private.document), spelling.spell(missingDocument)
		as := strings.NewReplacer(missing.document, private.document, missingDocument, rig.private.document)
		for _, request := range []struct {
			method, pattern string
			body            any
		}{
			{http.MethodGet, "/api/v1/artifacts/{id}/blocks/" + blockPrefix, nil},
			{http.MethodGet, "/api/v2/artifacts/{id}/blocks/" + blockPrefix, nil},
			{http.MethodPost, "/api/v1/artifacts/{id}/blocks/" + blockPrefix + "/keep", nil},
			{http.MethodPost, "/api/v1/artifacts/{id}/blocks/" + blockPrefix + "/keep", map[string]string{"text_sha256": "0000"}},
		} {
			hidden := dispatchRequest(t, rig.handler, request.method, private.path(request.pattern), request.body, unlistedPerson)
			answer := dispatchRequest(t, rig.handler, request.method, missing.path(request.pattern), request.body, unlistedPerson)
			for _, difference := range answerDifferences(hidden, answer, as) {
				t.Errorf("%s %s with %v, the id in %s: the private project's document %s", request.method, request.pattern, request.body, spelling.name, difference)
			}
		}
	}
}

// TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt: a document read by id,
// its text and the v2 read with its text, and the read of the project's documents, answer each
// credential as access.Resolve decides for its project. A broker token of the owner that lists the
// private project reads it, one that lists only another project is answered 404 as for a document
// that does not exist, and a personal token, of the owner or of the listed person, lists no project
// and so reads no private project's document. Every one of them reads the public project's
// document, as the person it acts for does.
func TestAnAgentCredentialReadsAPrivateProjectsDocumentWhereItsListCoversIt(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	ownerToken := mintPersonalToken(t, rig.handler, brokerTestPerson, "owner", nil).Token
	listedToken := mintPersonalToken(t, rig.handler, listedPerson, "listed", nil).Token
	type credential struct {
		name string
		send func(path string) *httptest.ResponseRecorder
		// readsPrivate is whether access.Resolve lets it read the private project.
		readsPrivate bool
	}
	credentials := []credential{
		{"a broker token listing the private project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, namingToken, http.MethodGet, path, nil)
		}, true},
		{"a broker token listing another project", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodGet, path, nil)
		}, false},
		{"the owner's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, ownerToken)
		}, false},
		{"the listed person's personal token", func(path string) *httptest.ResponseRecorder {
			return agentRequest(t, rig.handler, http.MethodGet, path, nil, listedToken)
		}, false},
	}
	for _, pattern := range []string{"/api/v1/artifacts/{id}", "/api/v1/artifacts/{id}/text", "/api/v2/artifacts/{id}?include=text",
		"/api/v1/projects/{key}/artifacts/{slug}/text", "/api/v2/projects/{key}/artifacts"} {
		for _, credential := range credentials {
			if public := credential.send(rig.public.path(pattern)); public.Code != http.StatusOK {
				t.Errorf("%s: %s reads the public project's document %d %s, want 200", pattern, credential.name, public.Code, public.Body.String())
			}
			private := credential.send(rig.private.path(pattern))
			switch {
			case credential.readsPrivate && private.Code != http.StatusOK:
				t.Errorf("%s: %s reads the private project's document %d %s, want 200", pattern, credential.name, private.Code, private.Body.String())
			case !credential.readsPrivate:
				missing := credential.send(missingPlace.path(pattern))
				want := strings.NewReplacer(missingDocument, rig.private.document, missingProject, rig.private.project).Replace(missing.Body.String())
				if private.Code != http.StatusNotFound || private.Code != missing.Code || private.Body.String() != want {
					t.Errorf("%s: %s reads the private project's document %d %s, and a missing one %d %s, want one 404",
						pattern, credential.name, private.Code, private.Body.String(), missing.Code, missing.Body.String())
				}
			}
		}
	}
}

// TestTheDocumentSocketOpensOnlyForAPersonWhoReadsTheProject: the document socket of the private
// project's document answers the unlisted person exactly as it answers a room no document has, and
// opens for the owner, for the listed person and, on the public project's document, for the
// unlisted person. A personal token is refused 401 there as everywhere on the socket, which admits
// a browser's sign-in alone.
func TestTheDocumentSocketOpensOnlyForAPersonWhoReadsTheProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{documentSocket: true})
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	socket := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/doc/"
	// open is the socket's answer to room under header: its status and, for a refused upgrade, the
	// process header, the content type and the body, which tell a reader as much as the status does.
	open := func(t *testing.T, room string, header http.Header) (int, string) {
		t.Helper()
		connection, response, err := dialLive(t, gws.DefaultDialer, socket+room, header)
		if connection != nil {
			_ = connection.Close()
			return response.StatusCode, ""
		}
		if response == nil {
			t.Fatalf("open the socket of %s: %v", room, err)
		}
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		return response.StatusCode, fmt.Sprintf("%s=%q Content-Type=%q %q", docs.ProcessHeader,
			response.Header.Get(docs.ProcessHeader), response.Header.Get("Content-Type"), body)
	}
	as := func(login string) http.Header { return http.Header{"X-Dispatch-User": {login}} }

	hiddenStatus, hidden := open(t, rig.private.document, as(unlistedPerson))
	missingStatus, missing := open(t, missingDocument, as(unlistedPerson))
	if hiddenStatus != http.StatusNotFound || hiddenStatus != missingStatus || hidden != missing {
		t.Errorf("the private project's document socket answers the unlisted person %d %s, and a room no document has %d %s, want one 404",
			hiddenStatus, hidden, missingStatus, missing)
	}
	for _, reader := range []struct {
		who, room, login string
	}{
		{"the private project's owner", rig.private.document, brokerTestPerson},
		{"the person its access list names", rig.private.document, listedPerson},
		{"the unlisted person, on the public project's document,", rig.public.document, unlistedPerson},
	} {
		if status, body := open(t, reader.room, as(reader.login)); status != http.StatusSwitchingProtocols {
			t.Errorf("%s opens the document socket %d %q, want 101", reader.who, status, body)
		}
	}
	token := http.Header{"Authorization": {"Bearer " + mintPersonalToken(t, rig.handler, brokerTestPerson, "socket", nil).Token}}
	for _, room := range []string{rig.private.document, missingDocument} {
		if status, body := open(t, room, token); status != http.StatusUnauthorized {
			t.Errorf("the owner's personal token opens the socket of %s %d %q, want 401", room, status, body)
		}
	}
}
