// private_project_documents_test.go holds the documents of a private project to the one rule of
// who reads a project (access.Resolve): every route whose path names a document, by its id, by its
// issue's or its project's slug, or as one of an issue's or a project's documents, answers a
// document of a project its caller does not read as a document that does not exist, and so does the
// document socket. The project's owner and a person its access list names read it, a public
// project's document answers as before, and an agent credential reads what its person sees and its
// list covers: a broker token that lists the private project reads it, one that lists another
// project does not, and a personal token, which lists none, reads no private project.
package api

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	// listedPerson is a full member the private project's access list names.
	listedPerson = "carol@example.com"
	// unlistedPerson is a full member the private project's access list does not name.
	unlistedPerson = "bob"
	// missingDocument is a document id that no artifact holds.
	missingDocument = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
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
		"{number}", "1", "{session_id}", "s1", "{point}", "x").Replace(pattern)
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

// place files an issue with a spec in project and writes a document of the project itself.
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
	document := createProjectDocument(t, rig.handler, project, "handbook.md", "# Handbook\n\nThe handbook of "+project+".\n")
	return documentPlace{project: project, issue: key, issueSlug: decodeBody[struct {
		Slug string `json:"slug"`
	}](t, spec).Slug, document: document.ID, documentSlug: document.Slug}
}

// namesADocument reports whether route's path names documents: an {id} the prefix layer reads as
// an artifact, anything under /artifacts/{id}, or the documents of an issue or of a project.
func namesADocument(route apiRoute) bool {
	return route.IDs != nil && route.IDs.Kind == "artifact" || strings.Contains(route.Pattern, "/artifacts/{id}") ||
		strings.Contains(route.Pattern, "/issues/{key}/artifacts") || strings.Contains(route.Pattern, "/projects/{key}/artifacts")
}

// hiddenDocumentCode is the not-found code route answers for documents of a project its caller does
// not read: the document's, as the route answers an id or a slug that names none, and the issue's or
// the project's for the documents of an issue or of a project.
func hiddenDocumentCode(route apiRoute) apicode.Code {
	switch {
	case route.IDs != nil && route.IDs.Kind == "artifact" || strings.Contains(route.Pattern, "/artifacts/{id}"),
		strings.Contains(route.Pattern, "{slug}"):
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
// (routeProbeBody) and a well-formed Idempotency-Key, so a row that reached its keyed layer would
// claim it rather than refuse it.
func probeAs(t *testing.T, route apiRoute, path, login string) *http.Request {
	t.Helper()
	var body any
	if route.Method != http.MethodGet {
		body = json.RawMessage(routeProbeBody(route))
	}
	request := newDispatchRequest(t, route.Method, path, body, login)
	request.Header.Set(contracts.IdempotencyKeyHeader, readOnlyProbeKey)
	return request
}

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
// not-found, or a request of the owner, of the listed person, or of the unlisted person for the
// public project's document is refused as one. A GET those three make runs its handler once. It
// answers the routes it walked, each as "<method> <pattern>".
func (rig *privateDocumentRig) documentCheckFaults(t *testing.T, routes []apiRoute, serve func(apiRoute) http.Handler) (faults, walked []string) {
	t.Helper()
	for _, route := range routes {
		if !namesADocument(route) {
			continue
		}
		name := route.Method + " " + route.Pattern
		walked = append(walked, name)
		ran := 0
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}
		mux := http.NewServeMux()
		mux.Handle(name, serve(route))
		send := func(place documentPlace, login string) *httptest.ResponseRecorder {
			ran = 0
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, probeAs(t, route, place.path(route.Pattern), login))
			return response
		}
		if hidden := send(rig.private, unlistedPerson); ran != 0 || !isHiddenAnswer(route, hidden) {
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
			case isHiddenAnswer(route, response) && ran == 0:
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
// header and the body, once the missing target is read as the private one in them. The ETag is
// compared where the two bodies are the same bytes, since it is a hash of the body.
func TestAPrivateProjectsDocumentAnswersAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	compared := 0
	for _, route := range (&server{}).routes() {
		if route.Method != http.MethodGet || !namesADocument(route) {
			continue
		}
		compared++
		name := route.Method + " " + route.Pattern
		hidden := dispatchRequest(t, rig.handler, route.Method, rig.private.path(route.Pattern), nil, unlistedPerson)
		missing := dispatchRequest(t, rig.handler, route.Method, missingPlace.path(route.Pattern), nil, unlistedPerson)
		private := strings.NewReplacer(missingDocument, rig.private.document, missingIssue, rig.private.issue,
			missingProject, rig.private.project)
		if want := private.Replace(missing.Body.String()); hidden.Code != missing.Code || hidden.Body.String() != want {
			t.Errorf("%s: the private project's document answers %d %s, and a missing one %d %s, want one answer",
				name, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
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
				t.Errorf("%s: the private project's document answers the header %s %q, and a missing one %q, want one answer", name, key, got, want)
			}
		}
	}
	if compared == 0 {
		t.Fatal("compared no GET route that names a document")
	}
	t.Logf("compared %d GET routes that name a document", compared)
}

// TestABlockPrefixOfAPrivateProjectsDocumentAnswersAsAMissingDocument: a block written as the
// prefix of a block id (8 hex digits and more, which the prefix layer looks up among the document's
// blocks) on a private project's document answers the unlisted person exactly as the same block
// prefix on a document that does not exist, at each block read, so the prefix layer's lookup of
// the document's blocks tells that person nothing of the document. The block's keep answers that
// person 404 ARTIFACT_NOT_FOUND before it reads a body, where a missing document's keep with no
// body is refused for the body first.
func TestABlockPrefixOfAPrivateProjectsDocumentAnswersAsAMissingDocument(t *testing.T) {
	t.Parallel()
	rig := newPrivateDocumentRig(t, testServerOptions{})
	const blockPrefix = "0123abcd"
	for _, pattern := range []string{"/api/v1/artifacts/{id}/blocks/" + blockPrefix, "/api/v2/artifacts/{id}/blocks/" + blockPrefix} {
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, rig.private.path(pattern), nil, unlistedPerson)
		missing := dispatchRequest(t, rig.handler, http.MethodGet, missingPlace.path(pattern), nil, unlistedPerson)
		want := strings.ReplaceAll(missing.Body.String(), missingDocument, rig.private.document)
		if hidden.Code != missing.Code || hidden.Body.String() != want {
			t.Errorf("GET %s: the private project's document answers %d %s, and a missing one %d %s, want one answer",
				pattern, hidden.Code, strings.TrimSpace(hidden.Body.String()), missing.Code, strings.TrimSpace(missing.Body.String()))
		}
	}
	keep := dispatchRequest(t, rig.handler, http.MethodPost, rig.private.path("/api/v1/artifacts/{id}/blocks/"+blockPrefix+"/keep"), nil, unlistedPerson)
	if code, _ := refusalOf(t, keep); keep.Code != http.StatusNotFound || code != apicode.ArtifactNotFound.V1Name() {
		t.Errorf("POST the keep of a block prefix of the private project's document answers %d %s, want 404 ARTIFACT_NOT_FOUND", keep.Code, keep.Body.String())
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
