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

// withinSeenDocument holds a route whose path names a document (documentPathOf) to the readers of
// that document's project, answering any other caller as the route answers a document that does
// not exist (missingDocumentAnswer). Where the sight gate holds the same row (heldBySight), it is
// the one rule of that document's sight, and answers a hidden document with this same answer, so
// this mounts nothing there: it holds what the gate does not, a mark of a document.
func (s *server) withinSeenDocument(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := documentPathOf(route)
	resolve, named := s.resolverOf(of)
	if !named || heldBySight(route) {
		return handler
	}
	refuse := s.missingDocumentAnswer(route, of)
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, refuse); ok {
			handler(w, r)
		}
	}
}

// missingDocumentAnswer writes what route answers documents that do not exist, from the caller's
// own spelling of the path: a document named by its id, the 404 the route gives an id that names
// none (idRoute.NotFound, else ARTIFACT_NOT_FOUND); a document named by its slug, the refusal of a
// slug its issue or its project holds no document under (documentReferenceError), but for the
// pre-mortem conversion, which refuses an issue no row holds in its own words (ConvertPremortem);
// the documents of an issue or of a project, the 404 of an issue or a project that does not exist,
// but for the /api/v1 list of an issue's documents, which answers an issue that does not exist an
// empty list. The answer is chosen from the route's facts at mount, so the closure holds no
// apiRoute.
func (s *server) missingDocumentAnswer(route apiRoute, of projectPath) http.HandlerFunc {
	var missing func(*http.Request) error
	switch {
	case of == projectPathArtifact, of == projectPathMarkedDocument:
		code := apicode.ArtifactNotFound
		if route.IDs != nil && !route.IDs.NotFound.IsZero() {
			code = route.IDs.NotFound
		}
		missing = func(*http.Request) error { return errorf(code, "artifact not found") }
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
// project now (viewerReads), its viewer read as viewerOf reads it (viewerAt): the one the sight
// gate resolved for the request where it carried one, so a request resolves its caller once, and
// today's, whatever cut the request reads at.
func (s *server) callerReads(ctx context.Context, caller model.Actor, project string) (bool, error) {
	viewer, err := s.viewerAt(ctx, caller)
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

func (s *server) hiddenDocumentRefs(ctx context.Context, caller model.Actor, references []text.Ref) ([]bool, error) {
	addresses := make([]string, 0, len(references))
	for _, ref := range references {
		if address, named := documentAddressOf(ref); named {
			addresses = append(addresses, address)
		}
	}
	hiddenAt, err := s.documentsHiddenFrom(ctx, caller, documentProjectsByAddress, addresses)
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
	viewer, err := s.viewerAt(ctx, caller)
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
