package api

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
)

// documentPathOf is the object whose project decides who reads the documents route's path names
// (withinSeenDocument): the artifact of a route whose {id} is an artifact (idRoute.Kind) or that
// stands under /artifacts/{id}, the issue of /issues/{key}/artifacts and every route under it, and
// the project of /projects/{key}/artifacts and every route under it. It reads the route's own
// pattern and id column, so it holds at either version and for a test hook as for any other route,
// and a route added under one of those paths is held without being named anywhere. A file of an
// agent's conversation belongs to no project, so /agents/{session_id}/artifacts names none.
func documentPathOf(route apiRoute) projectPath {
	switch {
	case route.IDs != nil && route.IDs.Kind == "artifact", holdsSegments(route.Pattern, "/artifacts/{id}"):
		return projectPathArtifact
	case holdsSegments(route.Pattern, "/issues/{key}/artifacts"):
		return projectPathIssue
	case holdsSegments(route.Pattern, "/projects/{key}/artifacts"):
		return projectPathProject
	}
	return projectPathNone
}

// holdsSegments reports whether pattern holds part as whole path segments.
func holdsSegments(pattern, part string) bool {
	return strings.Contains(pattern+"/", part+"/")
}

// withinSeenDocument runs the project check of the documents a route's path names
// (documentPathOf): a caller that does not read their project now is answered as for documents
// that do not exist (readsDocumentProjectOf, hiddenDocumentError). It runs inside the project and
// session checks and outside the body's decoder, the keyed layer and the upload's spool, so such a
// caller's request decodes no body, claims no key and runs no handler. Whether a route names a
// document is decided once, at mount, and every other route is returned unchanged and pays nothing.
// A request seenDocumentBeforeBlockPrefixes already held is not read again.
func (s *server) withinSeenDocument(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := documentPathOf(route)
	resolve, named := s.resolverOf(of)
	if !named {
		return handler
	}
	refuse := s.hiddenDocumentAnswer(route, of)
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Context().Value(documentCheckedKey{}) != nil {
			handler(w, r)
			return
		}
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, refuse); ok {
			handler(w, r)
		}
	}
}

// documentCheckedKey marks a request whose document seenDocumentBeforeBlockPrefixes held.
type documentCheckedKey struct{}

// seenDocumentBeforeBlockPrefixes runs the document check ahead of the prefix layer on a route
// that resolves a block written short among its document's blocks (idRoute.Blocks): that lookup
// reads the document's blocks and answers a block prefix that names none, or several, before the
// handler, which for a document whose project the caller does not read would answer what a
// missing document does not. A document {id} written short is left to withinSeenDocument, which
// judges the whole id the prefix layer resolves it to.
func (s *server) seenDocumentBeforeBlockPrefixes(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil || !route.IDs.Blocks {
		return handler
	}
	of := documentPathOf(route)
	resolve, named := s.resolverOf(of)
	if !named {
		return handler
	}
	refuse := s.hiddenDocumentAnswer(route, of)
	return func(w http.ResponseWriter, r *http.Request) {
		canonicalizeUUIDPath(r, "id")
		if mentions.IsIDPrefix(r.PathValue("id")) {
			handler(w, r)
			return
		}
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, refuse); ok {
			handler(w, r.WithContext(context.WithValue(r.Context(), documentCheckedKey{}, true)))
		}
	}
}

// hiddenDocumentError is the answer route gives the documents of a project its caller does not
// read: the answer it gives documents that do not exist. A document its path names by id answers
// the 404 the route answers an id that names none (idRoute.NotFound, else ARTIFACT_NOT_FOUND); one
// named by slug, the refusal of a slug its issue or project holds no document under, which lists no
// document (documentReferenceError); and the documents of an issue or a project, the 404 of an issue
// or a project that does not exist. The answer is built from the route's facts here, at mount, so the
// closure holds no apiRoute.
func hiddenDocumentError(route apiRoute, of projectPath) func(*http.Request) error {
	switch {
	case of == projectPathArtifact:
		code := apicode.ArtifactNotFound
		if route.IDs != nil && !route.IDs.NotFound.IsZero() {
			code = route.IDs.NotFound
		}
		return func(*http.Request) error { return errorf(code, "artifact not found") }
	case strings.Contains(route.Pattern, "{slug}"):
		version := route.Version
		return func(r *http.Request) error {
			key := r.PathValue("key")
			target := artifactTarget{Project: key}
			if of == projectPathIssue {
				target = artifactTarget{IssueKey: &key}
			}
			return documentReferenceError(version, target, r.PathValue("slug"), nil)
		}
	case of == projectPathIssue:
		return func(r *http.Request) error { return errorf(apicode.IssueNotFound, "no issue %s", r.PathValue("key")) }
	}
	return func(*http.Request) error { return errProjectNotFound() }
}

// hiddenDocumentAnswer writes what route answers documents that do not exist, for documents of a
// project its caller does not read, headers included: hiddenDocumentError's refusal, after the
// Vary a read of asksVaryingReads names, and the empty list GET /api/v1/issues/{key}/artifacts
// answers an issue that does not exist.
func (s *server) hiddenDocumentAnswer(route apiRoute, of projectPath) http.HandlerFunc {
	name := route.Method + " " + route.Pattern
	varies := asksVaryingReads[name]
	if name == "GET /api/v1/issues/{key}/artifacts" {
		return func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, []artifactRead{}) }
	}
	missing := hiddenDocumentError(route, of)
	return func(w http.ResponseWriter, r *http.Request) {
		if varies {
			w.Header().Add("Vary", contracts.DispatchAsksHeader)
		}
		s.writeHandlerError(w, r, missing(r))
	}
}

// asksVaryingReads are the document reads whose handler names Dispatch-Asks in Vary before it reads
// anything, since they answer markdown in the form that header asks for, so their answer for a
// missing document carries it too (getArtifactText, getArtifactV2, listIssueArtifactsV2,
// listProjectArtifactsV2). TestAPrivateProjectsDocumentAnswersAsAMissingOne compares every
// header of each document read with its answer for a missing document, so a read that comes to
// vary or stops is named there.
var asksVaryingReads = map[string]bool{
	"GET /api/v1/artifacts/{id}/text":                  true,
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":   true,
	"GET /api/v1/projects/{key}/artifacts/{slug}/text": true,
	"GET /api/v2/artifacts/{id}":                       true,
	"GET /api/v2/issues/{key}/artifacts":               true,
	"GET /api/v2/projects/{key}/artifacts":             true,
}

// documentSocket is the document service's socket as register mounts it: its handler, and its
// answer to a room of a document the person may not see.
type documentSocket interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
	RefuseHiddenDocument(http.ResponseWriter)
}

// seenDocumentSocket holds the document socket to the rule withinSeenDocument holds the document
// routes to, for the person at the browser: the socket admits a browser's sign-in alone
// (docs.Service.requestActor), so this reads the sign-in alone (Identity.Login) and resolves what
// that browser sees (model.BrowserActor, viewerOf). A room of a document whose project the person
// does not read now, or whose project or viewer cannot be read, is refused as the service refuses a
// room no document has (docs.Service.RefuseHiddenDocument). A request whose sign-in does not
// resolve, a room the service refuses by its spelling (no id as Dispatch writes it), and a room that
// resolves to no project go on to the service, which answers them as it always has.
func (s *server) seenDocumentSocket(socket documentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		room := r.PathValue("room")
		if s.deps.Identity == nil || !canonicalUUID(room) {
			socket.ServeHTTP(w, r)
			return
		}
		login, err := s.deps.Identity.Login(r)
		if err != nil {
			socket.ServeHTTP(w, r)
			return
		}
		project, _, err := artifactProject(r.Context(), s.deps.Store.Pool, room)
		if err == nil && project == "" {
			socket.ServeHTTP(w, r)
			return
		}
		if err == nil {
			var viewer model.Viewer
			if viewer, err = s.viewerOf(r, model.BrowserActor(login)); err == nil && viewerReads(viewer, project) {
				socket.ServeHTTP(w, r)
				return
			}
		}
		if err != nil {
			s.log().Error("dispatch: read the project of a document socket's room", "room", room, "error", err)
		}
		socket.RefuseHiddenDocument(w)
	}
}

// canonicalUUID reports whether value is a uuid written as Dispatch writes one, lower case with
// dashes: the one spelling the document socket opens a room by.
func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
