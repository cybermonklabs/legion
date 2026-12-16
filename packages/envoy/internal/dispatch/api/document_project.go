package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// documentPathOf is the object whose project decides who reads the documents route's path names
// (withinSeenDocument): the artifact of a route whose {id} is an artifact (idRoute.Kind) or that
// stands under /artifacts/{id}, the issue of /issues/{key}/artifacts and every route under it, the
// project of /projects/{key}/artifacts and every route under it, and the target of
// /me/marks/{kind}/{id}, a document where {kind} is one, whose {id} kind the prefix layer cannot
// name since it varies with {kind}. It reads the route's own pattern and id column, so it holds at
// either version and for a test hook as for any other route, and a route added under one of those
// paths is held without being named anywhere. A file of an agent's conversation belongs to no
// project, so /agents/{session_id}/artifacts names none.
func documentPathOf(route apiRoute) projectPath {
	switch {
	case route.IDs != nil && route.IDs.Kind == "artifact", holdsSegments(route.Pattern, "/artifacts/{id}"):
		return projectPathArtifact
	case holdsSegments(route.Pattern, "/issues/{key}/artifacts"):
		return projectPathIssue
	case holdsSegments(route.Pattern, "/projects/{key}/artifacts"):
		return projectPathProject
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return projectPathMarkedDocument
	}
	return projectPathNone
}

// holdsSegments reports whether pattern holds part as whole path segments.
func holdsSegments(pattern, part string) bool {
	return strings.Contains(pattern+"/", part+"/")
}

// withinSeenDocument runs the project check of the documents a route's path names
// (documentPathOf): a caller that does not read their project now is answered as for documents
// that do not exist (readsDocumentProjectOf, hiddenDocumentError). routeLayers wraps it around the
// route's handler alone, inside every other layer, so each of those - the body's decoder, the gates,
// the keyed layer and the upload's spool - answers such a request as it answers one for a document
// no row holds, and the handler never runs for it, but on a route of bodyCheckedFirst. A block
// written short among the document's blocks is resolved further out, by the prefix layer, which
// reads no block of such a document (resolveIDPrefixes). Whether a route names a document is
// decided once, at mount, and every other route is returned unchanged and pays nothing.
func (s *server) withinSeenDocument(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := documentPathOf(route)
	resolve, named := s.resolverOf(of)
	if !named {
		return handler
	}
	refuse := s.hiddenDocumentAnswer(route, of)
	if bodyCheckedFirst[route.Method+" "+route.Pattern] {
		missing := hiddenDocumentError(route, of)
		refuse = func(w http.ResponseWriter, r *http.Request) {
			handler(w, r.WithContext(context.WithValue(r.Context(), hiddenDocumentKey{}, missing(r))))
		}
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, refuse); ok {
			handler(w, r)
		}
	}
}

// bodyCheckedFirst are the routes whose handler refuses a body it cannot take before it reads the
// document its path names, all of them /api/v1 writes, so a request for a missing document with
// such a body is refused for its body. For a caller that does not read the document's project,
// withinSeenDocument runs their handler with the request marked (hiddenDocumentRefusal): the body
// is refused as for a missing document, and each handler's read of the document answers, before it
// reads anything, what that read answers a missing document: the mark's refusal
// (loadArtifactOfPath, storeArtifact), or the pre-mortem's own (convertPremortemRoute).
var bodyCheckedFirst = map[string]bool{
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":           true,
	"POST /api/v1/artifacts/{id}/versions":                         true,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": true,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":          true,
	"PUT /api/v1/me/documents/{id}/read":                           true,
	"POST /api/v1/projects/{key}/artifacts":                        true,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":        true,
}

// hiddenDocumentKey marks a request of bodyCheckedFirst whose caller does not read the project of
// the documents its path names. Its value is the refusal the route gives documents that do not
// exist (hiddenDocumentError).
type hiddenDocumentKey struct{}

// hiddenDocumentRefusal is the refusal a handler of bodyCheckedFirst answers in place of the
// documents r's path names, where its caller does not read their project (hiddenDocumentKey), and
// nil for every other request.
func hiddenDocumentRefusal(r *http.Request) error {
	refusal, _ := r.Context().Value(hiddenDocumentKey{}).(error)
	return refusal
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
	case of == projectPathArtifact, of == projectPathMarkedDocument:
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
	varies := route.VariesOnAsks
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

// documentSocket is the document service's socket as register mounts it: its handler, and its
// answer to a room of a document the person may not see.
type documentSocket interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
	RefuseHiddenDocument(http.ResponseWriter)
}

// seenDocumentSocket holds the document socket to the rule withinSeenDocument holds the document
// routes to, for the person at the browser: the socket admits a browser's sign-in alone
// (docs.Service.requestActor), so this reads the sign-in alone (Identity.Login) and asks whether that
// person reads the room's document (roomReadBy). A room the person does not read is refused as the
// service refuses a room no document has (docs.Service.RefuseHiddenDocument). A request whose
// sign-in does not resolve and a room the service refuses by its spelling (no id as Dispatch writes
// it) go on to the service, which answers them as it always has.
func (s *server) seenDocumentSocket(socket documentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Identity == nil || !canonicalUUID(r.PathValue("room")) {
			socket.ServeHTTP(w, r)
			return
		}
		login, err := s.deps.Identity.Login(r)
		if err != nil {
			socket.ServeHTTP(w, r)
			return
		}
		// The document service resolves the same sign-in again to admit the socket, so the
		// request carries this resolution to it and the open reads the sign-in once
		// (identity.WithLogin, TestASocketOpenReadsTheIssueAndTheCallerOnce). The heartbeat
		// reads a request made before this one, so it still reads the sign-in each time
		// (whileCallerResolves).
		r = r.WithContext(identity.WithLogin(r.Context(), login))
		if s.roomReadBy(r, login) {
			socket.ServeHTTP(w, r)
			return
		}
		socket.RefuseHiddenDocument(w)
	}
}

// roomReadBy answers whether the person signed in as login at a browser reads the project of the
// document whose room r's path names now (model.BrowserActor, callerReads): the rule
// seenDocumentSocket opens the socket by and signInStillReadsRoom keeps it open by. A room that
// resolves to no project - an agent's conversation's document, or no document at all - is read by
// whomever the document service admits. A room whose project or whose person's viewer cannot be
// read is not read, and the failed read is logged.
func (s *server) roomReadBy(r *http.Request, login string) bool {
	room := r.PathValue("room")
	project, _, err := artifactProject(r.Context(), s.deps.Store.Pool, room)
	if err == nil && project == "" {
		return true
	}
	if err == nil {
		var reads bool
		if reads, err = s.callerReads(r.Context(), model.BrowserActor(login), project); err == nil {
			return reads
		}
	}
	s.log().Error("dispatch: read the project of a document socket's room", "room", room, "error", err)
	return false
}

// canonicalUUID reports whether value is a uuid written as Dispatch writes one, lower case with
// dashes: the one spelling the document socket opens a room by.
func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

// callerReads answers whether caller, a request's credential as optionalActor resolves it, reads
// project now (viewerReads), its viewer read as viewerOf reads it: today's, whatever cut the request
// reads at.
func (s *server) callerReads(ctx context.Context, caller model.Actor, project string) (bool, error) {
	viewer, err := access.Resolve(asof.WithoutCut(ctx), s.deps.Store.Pool, caller)
	if err != nil {
		return false, err
	}
	return viewerReads(viewer, project), nil
}

// callerReadsIssue answers whether caller reads the project of the issue key now (callerReads),
// and true for a key no issue has, which names no project to hold it to.
func (s *server) callerReadsIssue(ctx context.Context, caller model.Actor, key string) (bool, error) {
	project, _, err := issueProject(asof.WithoutCut(ctx), s.deps.Store.Pool, key)
	if err != nil || project == "" {
		return err == nil, err
	}
	return s.callerReads(ctx, caller, project)
}

// documentAddressOf is the address of the document ref names, as the graph and the artifact's
// ref_key spell it (text.TargetID): the document of a reference to a document or to a block of one.
// A reference to anything else names none.
func documentAddressOf(ref text.Ref) (string, bool) {
	switch {
	case ref.Kind == "artifact":
		return text.TargetID(ref), true
	case ref.Kind == "block" && ref.Item == "":
		document := ref
		document.Kind, document.Block, document.Pin = "artifact", "", 0
		return text.TargetID(document), true
	}
	return "", false
}

// The statements documentsHiddenFrom reads documents' projects by: by their addresses
// (documentAddressOf) and by their ids, each a whole uuid.
const (
	documentProjectsByAddress = `select ref_key, project_key from artifacts where ref_key = any($1::text[]) and project_key is not null`
	documentProjectsByID      = `select id::text, project_key from artifacts where id = any($1::uuid[]) and project_key is not null`
)

// hiddenDocumentRefs answers, for each of references, whether it names a document (documentAddressOf)
// of a project caller does not read now: the rule withinSeenDocument holds a route's path to, for a
// read whose query names documents by their addresses (documentsHiddenFrom). It answers nil where
// none of them is hidden.
func (s *server) hiddenDocumentRefs(ctx context.Context, caller model.Actor, references []text.Ref) ([]bool, error) {
	return s.hiddenDocumentRefsSeenBy(ctx, s.callerViewerOnce(caller), references)
}

// hiddenDocumentRefsSeenBy is hiddenDocumentRefs for a read that resolved its caller's projects
// itself (seenBy).
func (s *server) hiddenDocumentRefsSeenBy(ctx context.Context, seen readerProjects, references []text.Ref) ([]bool, error) {
	addresses := make([]string, 0, len(references))
	for _, ref := range references {
		if address, named := documentAddressOf(ref); named {
			addresses = append(addresses, address)
		}
	}
	hiddenAt, err := s.documentsHiddenSeenBy(ctx, seen, documentProjectsByAddress, addresses)
	if err != nil || len(hiddenAt) == 0 {
		return nil, err
	}
	hidden := make([]bool, len(references))
	for index, ref := range references {
		address, named := documentAddressOf(ref)
		hidden[index] = named && hiddenAt[address]
	}
	return hidden, nil
}

// documentsHiddenFrom is the documents of keys, read by statement (documentProjectsByAddress or
// documentProjectsByID), that belong to a project caller does not read now (callerReads). A key no
// document holds and a document of no project, a file of an agent's conversation, are not hidden.
// The documents are read in one statement, as they stand now (asof.WithoutCut), since nothing moves a
// document between projects, and caller's viewer is resolved only where one of them belongs to a
// project.
func (s *server) documentsHiddenFrom(ctx context.Context, caller model.Actor, statement string, keys []string) (map[string]bool, error) {
	return s.documentsHiddenSeenBy(ctx, s.callerViewerOnce(caller), statement, keys)
}

// seenBy answers the projects one caller of a read reads now, once however many times a read asks
// it: a read that holds several kinds of target to the rule (hiddenRefs) and then resolves the
// short ids among the same projects (wholeReferences) resolves one viewer for all of them.
type readerProjects func(ctx context.Context) (model.Viewer, error)

// callerViewerOnce is the projects caller reads now (access.Resolve), read at the first call and
// answered from there on.
func (s *server) callerViewerOnce(caller model.Actor) readerProjects {
	var viewer model.Viewer
	read := false
	return func(ctx context.Context) (model.Viewer, error) {
		if read {
			return viewer, nil
		}
		resolved, err := access.Resolve(asof.WithoutCut(ctx), s.deps.Store.Pool, caller)
		if err != nil {
			return model.Viewer{}, err
		}
		viewer, read = resolved, true
		return viewer, nil
	}
}

// documentsHiddenSeenBy is documentsHiddenFrom for a read that resolved its caller's projects
// itself (seenBy), so several reads of one request resolve one viewer.
func (s *server) documentsHiddenSeenBy(ctx context.Context, seen readerProjects, statement string, keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	ctx = asof.WithoutCut(ctx)
	rows, err := s.deps.Store.Pool.Query(ctx, statement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the documents a request names: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Key, Project string }])
	if err != nil || len(projects) == 0 {
		return nil, err
	}
	viewer, err := seen(ctx)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, document := range projects {
		if !viewerReads(viewer, document.Project) {
			hidden[document.Key] = true
		}
	}
	return hidden, nil
}
