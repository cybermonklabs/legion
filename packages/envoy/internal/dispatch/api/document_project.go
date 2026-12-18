package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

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

func holdsSegments(pattern, part string) bool {
	return strings.Contains(pattern+"/", part+"/")
}

// withinSeenDocument holds the document a route's path names to the projects its caller reads
// (readsDocumentProjectOf), which is the hidden-document rule: a document of a project the caller
// does not read now answers as a document that does not exist, and on a route that names it by its
// id exactly so - the status, every byte of the body and every header - by construction. Such a
// route, whose handler reads the document by the id its path names (readsDocumentByID), reaches its
// handler for a hidden document too, marked with that document's id (markDocumentHidden), and the
// handler's read of the document by its id answers the marked id as an id no document has
// (loadArtifactRowByID): so every refusal the handler makes before that read, of the credential,
// the body or the input, is the one a missing id gets, and the 404 is the missing id's own. Every
// other route is refused here as documents that do not exist are answered (missingDocumentAnswer):
// a path that names the document by its issue's or its project's key, which the handlers read
// through the issue's or the project's loaders and no read by id, so a refusal of its input that a
// handler makes before that read can still tell a missing key from a hidden one, as for every read
// of a private project's issue by its key; and a test hook's live room, which its handler reads in
// this process's memory and not as a stored document. The layers outside keep to the rule too: a
// short id names no item of a project the caller does not read (resolveIDPrefixes), and a
// project-scoped write that names a hidden document by its id is refused as one that resolves to
// nothing (withinProjectScope).
func (s *server) withinSeenDocument(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := documentPathOf(route)
	resolve, named := s.resolverOf(of)
	if !named {
		return handler
	}
	hidden := s.hiddenDocumentAnswer(route, of, handler)
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, hidden); ok {
			handler(w, r)
		}
	}
}

// hiddenDocumentAnswer is what route answers a request withinSeenDocument finds naming a document
// of a project its caller does not read: for a route whose handler reads the document by its id
// (readsDocumentByID), the handler, with the request marked (markDocumentHidden); for every other
// route, the answer of documents that do not exist (missingDocumentAnswer). A path {id} the mark
// cannot read as an id, which no resolver finds a document under today, is given the route's answer
// of documents that do not exist too, its own 404 in its own words, rather than the handler, so the
// check fails closed: a mark that named no id would hide nothing from the handler's read by id.
func (s *server) hiddenDocumentAnswer(route apiRoute, of projectPath, handler http.HandlerFunc) http.HandlerFunc {
	missing := s.missingDocumentAnswer(route, of)
	if !readsDocumentByID(route, of) {
		return missing
	}
	return func(w http.ResponseWriter, r *http.Request) {
		if marked, ok := markDocumentHidden(r); ok {
			handler(w, marked)
			return
		}
		missing(w, r)
	}
}

// readsDocumentByID is whether route's handler reads the document its path names, of, by the id
// the path names it by (loadArtifactRowByID): a route under /artifacts/{id} whose {id} is a stored
// artifact's (idRoute.Kind), and the mark of a document, which its handler holds to exist by its
// id (requireMarkTarget). A test hook's {id} that names a live room rather than a stored document
// (idRoute.Reason) is read by no such read.
func readsDocumentByID(route apiRoute, of projectPath) bool {
	return of == projectPathMarkedDocument || of == projectPathArtifact && route.IDs != nil && route.IDs.Kind == "artifact"
}

// hiddenDocumentKey is the request-context key of the document a request's path names by its id
// whose project the request's caller does not read (withinSeenDocument), in canonical form.
type hiddenDocumentKey struct{}

// markDocumentHidden is r marked with the document its path's {id} names, which resolved to a
// project its caller does not read, so it is read in canonical form (postgresUUID), as the
// handler's read by id parses it, and false, with r as it was, for an {id} postgresUUID does not
// read as a uuid.
func markDocumentHidden(r *http.Request) (*http.Request, bool) {
	id, ok := postgresUUID(r.PathValue("id"))
	if !ok {
		return r, false
	}
	return r.WithContext(context.WithValue(r.Context(), hiddenDocumentKey{}, id)), true
}

// hidesDocument answers whether ctx carries the mark markDocumentHidden puts on id, a document id
// in canonical form: whether the request it belongs to names that document and its caller does not
// read the document's project.
func hidesDocument(ctx context.Context, id string) bool {
	hidden, marked := ctx.Value(hiddenDocumentKey{}).(string)
	return marked && hidden == id
}

// missingDocumentAnswer writes what route answers documents that do not exist, from the caller's
// own spelling of the path: for an artifact or a document's mark named by its id, which its handler
// reads by that id (readsDocumentByID) and a test hook's live room reads in memory, the 404 the
// route gives an id that names none (idRoute.NotFound, else ARTIFACT_NOT_FOUND), in the route's
// own words where it declares them (idRoute.NotFoundMessage), so the by-id text read answers
// ARTIFACT_TEXT_NOT_FOUND in a removed document's words; a document named by its slug, the refusal
// of a slug its issue or its project holds no document under (documentReferenceError), but for the
// pre-mortem conversion, which refuses an issue no row holds in its own words (ConvertPremortem);
// the documents of an issue or of a project, the 404 of an issue or a project that does not exist,
// but for the /api/v1 list of an issue's documents, which answers an issue that does not exist an
// empty list. The answer is chosen from the route's facts at mount, so the closure holds no
// apiRoute.
func (s *server) missingDocumentAnswer(route apiRoute, of projectPath) http.HandlerFunc {
	var missing func(*http.Request) error
	switch {
	case of == projectPathArtifact, of == projectPathMarkedDocument:
		code, message := apicode.ArtifactNotFound, "artifact not found"
		if route.IDs != nil && !route.IDs.NotFound.IsZero() {
			code = route.IDs.NotFound
		}
		if route.IDs != nil && route.IDs.NotFoundMessage != "" {
			message = route.IDs.NotFoundMessage
		}
		missing = func(*http.Request) error { return errorf(code, "%s", message) }
	case route.Method+" "+route.Pattern == premortemConvertRoute:
		missing = func(r *http.Request) error {
			return errorf(apicode.ArtifactNotFound, "no issue %s holds a document %q", r.PathValue("key"), r.PathValue("slug"))
		}
	case strings.Contains(route.Pattern, "{slug}"):
		version := route.Version
		missing = func(r *http.Request) error {
			key := r.PathValue("key")
			target := artifactTarget{Project: key}
			if of == projectPathIssue {
				target = artifactTarget{IssueKey: &key}
			}
			return documentReferenceError(version, target, r.PathValue("slug"), nil)
		}
	case route.Method+" "+route.Pattern == "GET /api/v1/issues/{key}/artifacts":
		return func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, http.StatusOK, []artifactRead{}) }
	case of == projectPathIssue:
		missing = func(r *http.Request) error { return errorf(apicode.IssueNotFound, "no issue %s", r.PathValue("key")) }
	default:
		missing = func(*http.Request) error { return errProjectNotFound() }
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.writeHandlerError(w, r, missing(r))
	}
}

type documentSocket interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
	ServeSignedIn(http.ResponseWriter, *http.Request, string)
	RefuseHiddenDocument(http.ResponseWriter)
	RefuseSignIn(http.ResponseWriter, error)
}

// documentFollowSocket is a document service that serves a follower's socket beside the document
// socket (docs.Service.ServeFollowHTTP and ServeFollowSignedIn).
type documentFollowSocket interface {
	documentSocket
	ServeFollowHTTP(http.ResponseWriter, *http.Request)
	ServeFollowSignedIn(http.ResponseWriter, *http.Request, string)
}

// followSocket is the follower's socket as seenDocumentSocket holds a documentSocket: its sign-in
// read, its refusals and the check of the room's project are the document socket's, and the room
// it serves is the follower's.
type followSocket struct{ documentFollowSocket }

func (socket followSocket) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	socket.ServeFollowHTTP(w, r)
}

func (socket followSocket) ServeSignedIn(w http.ResponseWriter, r *http.Request, login string) {
	socket.ServeFollowSignedIn(w, r, login)
}

// seenDocumentSocket holds the document socket to the rule withinSeenDocument holds the document
// routes to, for the person at the browser: the socket admits a browser's sign-in alone
// (docs.Service.ServeHTTP), so this reads the sign-in alone (Identity.Login), names that person on
// the request's access-log line as the service does, and asks whether that person reads the room's
// document (roomReadBy). A room the person reads is handed to the service with the login this read
// (docs.Service.ServeSignedIn), which reads the sign-in no second time; one the person does not
// read is refused as the service refuses a room no document has (docs.Service.RefuseHiddenDocument),
// so the access log names the same caller for both refusals. A sign-in that does not resolve, or
// that the API has no Identity to read, is refused here as the service refuses one
// (docs.Service.RefuseSignIn), so the service opens no socket the check did not judge. A room the
// service refuses by its spelling (no id as Dispatch writes it) goes on to the service, which
// refuses it before it reads anything.
func (s *server) seenDocumentSocket(socket documentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canonicalUUID(r.PathValue("room")) {
			socket.ServeHTTP(w, r)
			return
		}
		login, err := "", identity.ErrNoIdentity
		if s.deps.Identity != nil {
			login, err = s.deps.Identity.Login(r)
		}
		if err != nil {
			socket.RefuseSignIn(w, err)
			return
		}
		accesslog.Note(r.Context(), accesslog.KindUser, login)
		if s.roomReadBy(r, login) {
			socket.ServeSignedIn(w, r, login)
			return
		}
		socket.RefuseHiddenDocument(w)
	}
}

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

func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

// callerReads answers whether caller, a request's credential as optionalActor resolves it, reads
// project now (viewerReads), its viewer read as viewerOf reads it: today's, whatever cut the request
// reads at.
func (s *server) callerReads(ctx context.Context, caller model.Actor, project string) (bool, error) {
	viewer, err := s.viewerOf(ctx, caller)
	if err != nil {
		return false, err
	}
	return viewerReads(viewer, project), nil
}

func (s *server) callerReadsIssue(ctx context.Context, caller model.Actor, key string) (bool, error) {
	project, _, err := issueProject(asof.WithoutCut(ctx), s.deps.Store.Pool, key)
	if err != nil || project == "" {
		return err == nil, err
	}
	return s.callerReads(ctx, caller, project)
}

// documentReadBy holds a document a reader names by its id outside the route table to the rule
// withinSeenDocument holds the document routes to: nil where caller reads the project of document
// id now (callerReads), or the document belongs to no project, and otherwise the 404
// ARTIFACT_NOT_FOUND an id no document has is answered with, so a hidden document reads as a
// missing one. The /ws/live document view reads it (runDocumentView), whose subscribe frame names
// the document and passes through no route of the table.
func (s *server) documentReadBy(ctx context.Context, caller model.Actor, id string) error {
	project, _, err := artifactProject(ctx, s.deps.Store.Pool, id)
	if err != nil || project == "" {
		return err
	}
	reads, err := s.callerReads(ctx, caller, project)
	if err != nil {
		return err
	}
	if !reads {
		return errorf(apicode.ArtifactNotFound, "artifact not found")
	}
	return nil
}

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

const (
	documentProjectsByAddress = `select ref_key, project_key from public.artifacts where ref_key = any($1::text[]) and project_key is not null`
	documentProjectsByID      = `select id::text, project_key from public.artifacts where id = any($1::uuid[]) and project_key is not null`
)

// hiddenDocumentRefs is, at the index of each of references, whether it names a document, or a
// block of one, that documentsHiddenFrom answers hidden from the caller ctx carries; nil where none
// is.
func (s *server) hiddenDocumentRefs(ctx context.Context, references []text.Ref) ([]bool, error) {
	addresses := make([]string, 0, len(references))
	for _, ref := range references {
		if address, named := documentAddressOf(ref); named {
			addresses = append(addresses, address)
		}
	}
	hiddenAt, err := s.documentsHiddenFrom(ctx, documentProjectsByAddress, addresses)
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
// documentProjectsByID), that belong to a project the caller does not read now (viewerReads), its
// projects the ones ctx carries (requestViewer). A key no document holds and a document of no
// project, a file of an agent's conversation, are not hidden. The documents are read in one
// statement, as they stand now (asof.WithoutCut), since nothing moves a document between projects,
// and the caller's projects are read only where one of them belongs to a project.
func (s *server) documentsHiddenFrom(ctx context.Context, statement string, keys []string) (map[string]bool, error) {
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
	reads, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, document := range projects {
		if !viewerReads(reads, document.Project) {
			hidden[document.Key] = true
		}
	}
	return hidden, nil
}
