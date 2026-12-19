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

// documentRowOf is the one document a route's path names: by its id (projectPathArtifact), or as
// the target of a mark (projectPathMarkedDocument).
func documentRowOf(route apiRoute) projectPath {
	switch {
	case route.IDs != nil && route.IDs.Kind == "artifact", holdsSegments(route.Pattern, "/artifacts/{id}"):
		return projectPathArtifact
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return projectPathMarkedDocument
	}
	return projectPathNone
}

func holdsSegments(pattern, part string) bool {
	return strings.Contains(pattern+"/", part+"/")
}

// withinSeenDocument holds a route the sight gate admits every full member to while no statement
// holds its rows (sightUntilPrivate) and whose path names one document (documentRowOf) - a person's
// read state of a document and a mark of one - to the projects its caller reads
// (readsDocumentProjectOf). A document of a project the caller does not read now answers exactly as
// a document that does not exist - the status, every byte of the body and every header - by
// construction: the route, whose handler reads the document by the id its path names
// (readsDocumentByID), reaches its handler for a hidden document too, marked with that document's id
// (markDocumentHidden), and the handler's read of the document by its id answers the marked id as
// an id no document has (loadArtifactRowByID), so every refusal the handler makes before that read,
// of the credential, the body or the input, is the one a missing id gets, and the 404 is the missing
// id's own. Every other route whose path names a document is sightPath on that document's row,
// where the gate is the document's one rule and answers a hidden document and a missing one alike
// before any key is claimed or any body decoded; the census of every route that names a document
// (documentCheckFaults) holds the table to that.
func (s *server) withinSeenDocument(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := documentRowOf(route)
	if route.Sight != sightUntilPrivate || of == projectPathNone {
		return handler
	}
	resolve, _ := s.resolverOf(of)
	hidden := s.hiddenDocumentAnswer(route, of, handler)
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, hidden); ok {
			handler(w, r)
		}
	}
}

// hiddenDocumentAnswer is what route answers a request withinSeenDocument finds naming a document
// of a project its caller does not read: for a route whose handler reads the document by its id
// (readsDocumentByID), the handler, with the request marked (markDocumentHidden); for any other,
// the answer of a document that does not exist (missingDocumentAnswer). A path {id} the mark
// cannot read as an id, which no resolver finds a document under today, is given the route's answer
// of a document that does not exist too, its own 404 in its own words, rather than the handler, so
// the check fails closed: a mark that named no id would hide nothing from the handler's read by id.
func (s *server) hiddenDocumentAnswer(route apiRoute, of projectPath, handler http.HandlerFunc) http.HandlerFunc {
	missing := s.missingDocumentAnswer(route)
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

// missingDocumentAnswer writes what route answers a document that does not exist, named by its id
// or as a mark's target, the paths withinSeenDocument holds: the 404 the route gives an id that
// names none (idRoute.NotFound, else ARTIFACT_NOT_FOUND), in the route's own words where it
// declares them (idRoute.NotFoundMessage). The answer is chosen from the route's facts at mount,
// so the closure holds no apiRoute.
func (s *server) missingDocumentAnswer(route apiRoute) http.HandlerFunc {
	code, message := apicode.ArtifactNotFound, "artifact not found"
	if route.IDs != nil && !route.IDs.NotFound.IsZero() {
		code = route.IDs.NotFound
	}
	if route.IDs != nil && route.IDs.NotFoundMessage != "" {
		message = route.IDs.NotFoundMessage
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.writeHandlerError(w, r, errorf(code, "%s", message))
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
// refuses it before it reads anything. What the person sees was resolved by the sight gate in
// front of this (browserViewer) and is carried on the request, so an upgrade resolves it once.
func (s *server) seenDocumentSocket(socket documentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !canonicalUUID(r.PathValue("room")) {
			socket.ServeHTTP(w, r)
			return
		}
		login, err := "", identity.ErrNoIdentity
		if s.deps.Identity != nil {
			// The upgrade's one resolution of its caller, added to its authentication time and
			// observed as it returns, since the upgraded request runs for the socket's whole life
			// (DocumentSocketIdentity, timeAuth).
			login, err = documentSocketIdentity{signIn: s.deps.Identity}.Login(r)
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
