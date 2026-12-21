package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
// handler for a hidden document too, marked with that document's id (markedByID), and the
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
// (readsDocumentByID), the handler, with the request marked, or where the mark cannot read the
// path's {id}, the answer of documents that do not exist, so the check fails closed (markedByID);
// for every other route, the answer of documents that do not exist (missingDocumentAnswer).
func (s *server) hiddenDocumentAnswer(route apiRoute, of projectPath, handler http.HandlerFunc) http.HandlerFunc {
	missing := s.missingDocumentAnswer(route, of)
	if !readsDocumentByID(route, of) {
		return missing
	}
	return markedByID(handler, missing)
}

// readsDocumentByID is whether route's handler reads the document its path names, of, by the id
// the path names it by (loadArtifactRowByID): a route under /artifacts/{id} whose {id} is a stored
// artifact's (idRoute.Kind), and the mark of a document, which its handler holds to exist by its
// id (requireMarkTarget). A test hook's {id} that names a live room rather than a stored document
// (idRoute.Reason) is read by no such read.
func readsDocumentByID(route apiRoute, of projectPath) bool {
	return of == projectPathMarkedDocument || of == projectPathArtifact && route.IDs != nil && route.IDs.Kind == "artifact"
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

// documentSocket is the document service as the document socket's chain hands it a socket
// (documentSocketHandler): ServeHTTP, which takes the caller the chain decided
// (docs.WithSocketCaller) and the projects it sees (docs.WithSocketViewer), and the refusal of a
// room whose project that caller does not read.
type documentSocket interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
	RefuseHiddenDocument(http.ResponseWriter)
}

// seenDocumentSocket holds the document socket to the rule withinSeenDocument holds the document
// routes to, for the credential that admitted the socket: the person a sign-in names, read as that
// person's browser, or a broker-issued token's caller as the upgrade decided it, with the token's
// credential and its list (documentSocketReaderKey, which the credential rule and the token's
// caller (decideDocumentSocketCaller) put on the request beside the caller they hand the
// service). It asks whether that credential reads the room's document (roomViewedBy). A room it
// reads is handed to the service with the projects that credential sees (docs.WithSocketViewer),
// by which the socket is shown what holds creation; the service takes the caller handed on the
// request and reads no credential of its own. One it does not read is refused as the service
// refuses a room no document has (docs.Service.RefuseHiddenDocument), so the access log names the
// same caller for both refusals. A room the service refuses by its spelling (no id as Dispatch
// writes it) goes on to the service, which refuses it before it reads anything. A request that
// reaches this with no credential judged, which the mounted chain never sends, is refused as a
// credential the socket does not admit, so the service opens no socket the check did not judge.
func (s *server) seenDocumentSocket(socket documentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reader, judged := r.Context().Value(documentSocketReaderKey{}).(model.Actor)
		if !judged {
			writeError(w, r, apicode.DocSocketCredentialRefused, docSocketCredentialRefusal)
			return
		}
		if !canonicalUUID(r.PathValue("room")) {
			socket.ServeHTTP(w, r)
			return
		}
		viewer, reads := s.roomViewedBy(r, reader)
		if !reads {
			socket.RefuseHiddenDocument(w)
			return
		}
		socket.ServeHTTP(w, r.WithContext(docs.WithSocketViewer(r.Context(), viewer)))
	}
}

// roomViewedBy answers whether reader, a document socket's credential as seenDocumentSocket reads
// it, reads the room's document, as roomReadBy does, and the projects reader sees (viewerOf), nil
// where they could not be read: a room of no project is read by everyone, whether or not their
// projects read.
func (s *server) roomViewedBy(r *http.Request, reader model.Actor) (*model.Viewer, bool) {
	room := r.PathValue("room")
	project, _, err := artifactProject(r.Context(), s.deps.Store.Pool, room)
	if err == nil {
		viewer, viewerErr := s.viewerOf(r.Context(), reader)
		switch {
		case viewerErr == nil:
			return &viewer, project == "" || viewerReads(viewer, project)
		case project == "":
			s.log().Error("dispatch: read the projects of a document socket's caller", "room", room, "error", viewerErr)
			return nil, true
		}
		err = viewerErr
	}
	s.log().Error("dispatch: read the project of a document socket's room", "room", room, "error", err)
	return nil, false
}

// roomReadBy is whether reader, a document socket's credential as seenDocumentSocket reads it,
// reads the project of the document r's room names (callerReads). A document of no project reads
// to everyone. A read that fails is logged and answered no, so the socket stays shut.
func (s *server) roomReadBy(r *http.Request, reader model.Actor) bool {
	room := r.PathValue("room")
	project, _, err := artifactProject(r.Context(), s.deps.Store.Pool, room)
	if err == nil && project == "" {
		return true
	}
	if err == nil {
		var reads bool
		if reads, err = s.callerReads(r.Context(), reader, project); err == nil {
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

// unreadAsMissing is err, or pgx.ErrNoRows, the answer of a row that is not there, where err is nil
// and caller does not read project now (callerReads): for a read that found the row of an object of
// project, which an object of no project ("") is read by everyone.
func (s *server) unreadAsMissing(ctx context.Context, caller model.Actor, project string, err error) error {
	if err != nil || project == "" {
		return err
	}
	reads, err := s.callerReads(ctx, caller, project)
	if err == nil && !reads {
		return pgx.ErrNoRows
	}
	return err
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

// The statements hiddenFromCaller reads the projects of a request's documents by: by their address
// or by their id.
const (
	documentProjectsByAddress = `select ref_key, project_key from public.artifacts where ref_key = any($1::text[]) and project_key is not null`
	documentProjectsByID      = `select id::text, project_key from public.artifacts where id = any($1::uuid[]) and project_key is not null`
)

// hiddenDocumentRefs is, at the index of each of references, whether it names a document, or a
// block of one, that hiddenFromCaller answers hidden from the caller ctx carries; nil where none
// is.
func (s *server) hiddenDocumentRefs(ctx context.Context, references []text.Ref) ([]bool, error) {
	addresses := make([]string, 0, len(references))
	for _, ref := range references {
		if address, named := documentAddressOf(ref); named {
			addresses = append(addresses, address)
		}
	}
	hiddenAt, err := s.hiddenFromCaller(ctx, documentProjectsByAddress, addresses)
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

// hiddenFromCaller is the documents of keys, read by statement (documentProjectsByAddress or
// documentProjectsByID), that belong to a project the caller does not read now (viewerReads), its
// projects the ones ctx carries (requestViewer). A key no document holds and a document of no
// project, a file of an agent's conversation, are not hidden. The documents are read in one
// statement, as they stand now (asof.WithoutCut), since nothing moves one between projects, and the
// caller's projects are read only where one of them belongs to a project.
func (s *server) hiddenFromCaller(ctx context.Context, statement string, keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	ctx = asof.WithoutCut(ctx)
	rows, err := s.deps.Store.Pool.Query(ctx, statement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the objects a request names: %w", err)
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
	for _, object := range projects {
		if !viewerReads(reads, object.Project) {
			hidden[object.Key] = true
		}
	}
	return hidden, nil
}
