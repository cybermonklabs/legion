package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var errSearchWithoutViewer = errors.New("search: caller's viewer was not resolved")

// requireSearchViewer rejects the zero or inconsistent viewer before a search reads the database.
// Resolve sets Open to the inverse of Restricted, even for a reader who sees no projects, and the
// server's own viewer has the same invariant. The zero value has neither flag and is not a viewer
// resolved from a caller; accepting it silently turns every project result into an empty answer.
func requireSearchViewer(viewer model.Viewer) error {
	if viewer.Open == viewer.Restricted {
		return errSearchWithoutViewer
	}
	return nil
}

// actingReader is the credential a read of the graph answers for: the person at the browser,
// the session a broker-issued token proved, or the person a personal token belongs to, as the
// record stores an actor (model.Actor.Recorded). Every read that reaches the node and tuple
// store takes one, and a node reserved for its author answers to that author alone - to a
// reader who is anybody else, such a node is one the graph does not hold (refs' visibility
// registry).
//
// A request whose credential does not resolve is the caller's error, answered as every gate on
// this server answers one; a route that admits an unauthenticated caller gets the zero actor,
// which proves no author (graphstore.ProvesAuthor) and so reads no author-private node.
func (s *server) actingReader(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, false
	}
	return actor, true
}

// actingViewer is actingReader beside what the request's caller may read now: the viewer the
// sight gate resolved and carried (viewerAt), else access.Resolve over the live credential
// optionalActor resolved. It keeps the credential for command-bar runs' person-scope check;
// the recorded actor is what a read compares an item's author with (refs' visibility registry).
// The viewer holds the projects the credential may read now (access.ProjectClause), even for
// a request with a past-time cut. A credential that does not resolve is refused as actingReader
// refuses it, and a viewer that cannot be read is a failed read.
func (s *server) actingViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	viewer, err := s.viewerAt(r.Context(), actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	return actor, viewer, true
}

// readsProjectOf answers whether the object r's path names belongs to a project the caller of r
// reads now, and where it does not, writes the refusal and answers false. A credential that does
// not resolve and a viewer that cannot be read are refused as actingViewer refuses them, and a
// failed read of the object's project (resolve) is a 500. An object that resolves to no project,
// one that does not exist among them, or to a project the caller does not read writes missing, so
// an object of a project the caller does not read answers exactly as one that does not exist. A
// viewer that sees every project reads it, and so does one whose projects (access.Resolve's Sees)
// name it, as the read of a search record's hit decides it (search_records_read.go). Both versions
// of a comment thread's followers ask it of the comment (projectOfComment).
func (s *server) readsProjectOf(w http.ResponseWriter, r *http.Request, resolve projectResolver, missing error) bool {
	_, viewer, ok := s.actingViewer(w, r)
	if !ok {
		return false
	}
	project, _, err := resolve(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return false
	}
	if project == "" || !viewerReads(viewer, project) {
		s.writeHandlerError(w, r, missing)
		return false
	}
	return true
}

// readsDocumentProjectOf holds the documents r's path names to the rule readsProjectOf holds a
// comment to: where resolve answers the project they belong to and the caller of r does not read it
// now, it hands the request to hidden, the answer of a hidden document (withinSeenDocument), and
// answers false. The caller is the request's own credential as optionalActor resolves it, whose
// projects are the request's (requestViewer, read through access.Resolve where no layer outside read
// them): a personal token or a broker token is held to what it reads, never to what its person reads
// at a browser. A credential that does not resolve is refused first, as actingViewer refuses it,
// before anything of the path is read: so it gets the same 401 or 503 whether the document,
// issue or project the path names exists or not, and never a handler's refusal of its input that a
// missing target would get and an existing one would not. A path that resolves to no project - a
// file of an agent's conversation, which no project owns, or a document, an issue or a project that
// no row holds - is the handler's to answer, as it always was, and reads no projects here. resolve
// reads the rows as they stand now (asof.WithoutCut), since nothing moves a document between
// projects, and the viewer is today's (viewerOf). A failed read of the project is a 500. The
// request it answers carries the caller it resolved (withResolvedCaller); once the path resolves to
// a project, that request and the one it hands hidden carry that caller's projects too
// (withRequestViewer), the read the sight gate in front of it made, so the handler resolves neither
// again. withinSeenDocument asks it for a route the sight gate admits every full member to whose
// path names one document: a person's read state of a document and a mark of one.
func (s *server) readsDocumentProjectOf(w http.ResponseWriter, r *http.Request, resolve projectResolver, hidden http.HandlerFunc) (*http.Request, bool) {
	r = s.withResolvedCaller(r)
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return r, false
	}
	project, _, err := resolve(asof.WithoutCut(r.Context()), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read the project of %s: %w", r.URL.Path, err))
		return r, false
	}
	if project == "" {
		return r, true
	}
	r = requestWithViewer(r, caller)
	viewer, err := s.requestViewer(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return r, false
	}
	if !viewerReads(viewer, project) {
		hidden(w, r)
		return r, false
	}
	return r, true
}

func viewerReads(viewer model.Viewer, project string) bool {
	return viewer.All || slices.Contains(viewer.Sees, project)
}

// unreadProject checks the node's project. A node with no project passes for an open viewer or
// the server. Reference reads check access to the owning file separately.
func unreadProject(viewer model.Viewer, project string) bool {
	if project == "" {
		return !viewer.Open && !viewer.All
	}
	return !viewerReads(viewer, project)
}

// callerViewer is the projects the caller of a request a gate already admitted may read now
// (viewerAt), for a helper that writes no refusal of its own: the request's one read where the
// request carries it. It resolves that caller again on a context its access-log line is masked
// from (accesslog.Detached), as a socket's credential check does (whileCallerResolves): the line
// names the caller the request was admitted as, and a bearer's second resolution would otherwise
// replace the session its write named with the token alone.
func (s *server) callerViewer(r *http.Request) (model.Viewer, error) {
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return model.Viewer{}, err
	}
	return s.viewerAt(r.Context(), caller)
}

func (s *server) requestCredentialArgument(r *http.Request) ([]byte, error) {
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return nil, err
	}
	return access.CredentialArgument(caller)
}

// viewerOf resolves the caller's present access, and a request's one read of it (requestViewer)
// is this read. WithoutCut keeps the pool from binding the resolution query to a past cut;
// VisibleProjectsSQL also names public.projects explicitly so other callers of Resolve read
// present projects even under a cut.
func (s *server) viewerOf(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return access.Resolve(asof.WithoutCut(ctx), s.deps.Store.Pool, caller)
}

// viewerAt is the projects caller reads now on ctx: the request's one read where ctx carries it
// (withRequestViewer) - the sight gate's, for every route that reads the viewer - else a read of
// its own, kept on no context, a socket's heartbeat among those (whileCallerResolves).
func (s *server) viewerAt(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	return s.requestViewer(withRequestViewer(ctx, caller))
}

// snapshotViewerOf is what the caller ctx carries (withRequestViewer) sees, read on q, the
// snapshot a handler reads its rows in, and ctx carrying that read for every read behind it on
// the context (requestViewer, viewerAt, viewerFrom). The rows the snapshot reads are then held to
// the grants of that same snapshot, so a project the caller lost after the sight gate's read, which
// judged the request before its body was read, holds back every row of it, whenever written. It
// reads on q, the snapshot's own connection, and never on a second one from the pool, which would
// read outside the snapshot. It resolves exactly the caller the carried read is of
// (requestViewerOf). The viewer it answers is that person's own read, as requestViewer answers it;
// a project-scoped credential's write keeps on the context the project its token lists, as the
// carried read did (holdListedProject, R-35), so a hold behind it (viewerFrom) reads that project
// as before. A viewer held for no credential (withHeldViewer, held) is no caller's read: it is
// answered as it stands. Every other carried caller, the anonymous one included, is read again.
// It reads the present grants even at a cut: a cut's own transaction binds the read to its cut
// whatever the context names (store's cutTx), and VisibleProjectsSQL names public.projects, which no
// cut's shadow replaces, and access tables a cut does not shadow. A context that carries no read
// fails closed (errNoRequestViewer), and so does a carried read that failed.
func snapshotViewerOf(ctx context.Context, q store.Queryer) (context.Context, model.Viewer, error) {
	lazy, ok := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !ok {
		return ctx, model.Viewer{}, errNoRequestViewer
	}
	if lazy.read.Load() && lazy.err != nil {
		return ctx, model.Viewer{}, lazy.err
	}
	if lazy.held {
		return ctx, lazy.viewer, nil
	}
	read, err := access.Resolve(asof.WithoutCut(ctx), q, lazy.caller)
	if err != nil {
		return ctx, model.Viewer{}, err
	}
	next := &lazyViewer{caller: lazy.caller, viewer: read}
	if listed := lazy.listed.Load(); listed != nil {
		holdListed(next, read, *listed)
	}
	return withReadViewer(ctx, next), read, nil
}

// requestViewerKey is the request-context key of the projects the request's caller reads
// (withRequestViewer). It is the one carrier of what a request's caller sees: the sight gate puts
// it on the request and reads it (requestViewerOf), and every layer and handler behind reads that
// read (requestViewer, viewerFrom).
type requestViewerKey struct{}

// lazyViewer is the projects caller reads now, read the first time a read asks for them
// (requestViewer) and kept for every later one; read reports, once it has been, that viewer and
// err hold that read (viewerFrom). hold, where the sight gate set it on a project-scoped
// credential's write (holdListedProject), is that viewer seeing the project the token names as
// well, which the handler's holds read in its place (viewerFrom); requestViewer answers viewer.
// listed is the project that hold adds, set whether or not that read needed it, so a later read
// of the same caller's grants in a snapshot holds it again (snapshotViewerOf). held marks a viewer
// held for no credential (withHeldViewer), which no later read resolves again.
type lazyViewer struct {
	caller model.Actor
	held   bool
	once   sync.Once
	read   atomic.Bool
	viewer model.Viewer
	err    error
	hold   atomic.Pointer[model.Viewer]
	listed atomic.Pointer[string]
}

// errNoRequestViewer means the context lacks the viewer (requestViewer) or the authenticated
// caller needed to resolve it (conversationVisibility). Return 500 rather than treating the
// caller as someone who reads nothing.
var errNoRequestViewer = errors.New("api: the caller's projects were read on a request that carries none")

// errViewerCallerMismatch is the failure of a read of the caller's projects on a context that
// carries another caller's (withRequestViewer): a request has one caller, so a second is a fault of
// the code, answered 500 rather than with the first caller's projects.
var errViewerCallerMismatch = errors.New("api: the caller's projects were read on a request that carries another caller's")

// withRequestViewer is ctx carrying the projects caller reads now (viewerOf), read the first time
// a read on ctx, or on a context made from it, asks for them (requestViewer) and kept for every
// later read: so a request that needs them in more than one place reads them once, and never where
// nothing asks. caller is the request's own credential as optionalActor resolves it; a request
// has one caller (resolvedCallerKey), so a ctx that already carries the projects of a caller
// access.Resolve reads alike (access.ResolvesAlike) is answered as it stands, and one that carries
// another caller's is answered a context whose every read of the caller's projects fails
// (errViewerCallerMismatch).
func withRequestViewer(ctx context.Context, caller model.Actor) context.Context {
	if carried, ok := ctx.Value(requestViewerKey{}).(*lazyViewer); ok {
		if access.ResolvesAlike(carried.caller, caller) {
			return ctx
		}
		return withReadViewer(ctx, &lazyViewer{caller: caller, err: errViewerCallerMismatch})
	}
	return context.WithValue(ctx, requestViewerKey{}, &lazyViewer{caller: caller})
}

// withHeldViewer is ctx carrying viewer as read already, for a reader no credential resolves
// to: the restricted reader a stored text every reader of an ask reads is held to
// (heldToAskReaders), and a test's viewer. A later withRequestViewer on it for a credential is
// a second caller, and fails (errViewerCallerMismatch).
func withHeldViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return withReadViewer(ctx, &lazyViewer{viewer: viewer, held: true})
}

// withReadViewer is ctx carrying held, marked read without a read of its own.
func withReadViewer(ctx context.Context, held *lazyViewer) context.Context {
	held.once.Do(func() { held.read.Store(true) })
	return context.WithValue(ctx, requestViewerKey{}, held)
}

// requestWithViewer is r whose context carries the projects caller reads (withRequestViewer), and
// r itself where it already carries them.
func requestWithViewer(r *http.Request, caller model.Actor) *http.Request {
	if ctx := withRequestViewer(r.Context(), caller); ctx != r.Context() {
		return r.WithContext(ctx)
	}
	return r
}

// requestViewer is the projects the caller ctx carries reads now (withRequestViewer), read with no
// cut (viewerOf) the first time any read asks, on the context of that read.
func (s *server) requestViewer(ctx context.Context) (model.Viewer, error) {
	lazy, carried := ctx.Value(requestViewerKey{}).(*lazyViewer)
	if !carried {
		return model.Viewer{}, errNoRequestViewer
	}
	lazy.once.Do(func() {
		lazy.viewer, lazy.err = s.viewerOf(ctx, lazy.caller)
		lazy.read.Store(true)
	})
	return lazy.viewer, lazy.err
}

// readerViewing is who carrying the projects caller reads now (model.Actor.Viewer), read once for r
// (withRequestViewer, requestViewer): the reader a read that counts the reference graph counts for
// (countReads), so that no count it answers holds an edge of a project the caller does not read.
// caller is r's caller as the route already resolved it (optionalActor, resolveCaller), its
// credential kept, so the read looks its caller up once a request rather than again for its
// counts. It is read before the read's own transaction opens, since a pool read inside one is
// refused (poolguard.ErrNestedAcquire). A read at a past time counts nothing (readIssueParts,
// queueAskDetails), so it reads no projects for one and answers who as it stands.
func (s *server) readerViewing(r *http.Request, caller, who model.Actor) (model.Actor, error) {
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		return who, nil
	}
	viewer, err := s.requestViewer(withRequestViewer(r.Context(), caller))
	if err != nil {
		return who, err
	}
	who.Viewer = &viewer
	return who, nil
}

// countingReader is the request's caller, resolved once (resolveCaller), as the reader of a read
// whose answer counts the reference graph for it (readerViewing), with the request that carries
// that caller. A caller that does not resolve, or whose projects cannot be read, is answered
// here, and false.
func (s *server) countingReader(w http.ResponseWriter, r *http.Request) (model.Actor, *http.Request, bool) {
	caller, resolved, ok := s.resolveCaller(w, r)
	if !ok {
		return model.Actor{}, r, false
	}
	who, err := s.readerViewing(resolved, caller, caller.Recorded())
	if err != nil {
		s.writeHandlerError(w, resolved, err)
		return model.Actor{}, resolved, false
	}
	return who, resolved, true
}

// requestReader is the credential actingReader resolves, for a helper that holds the request
// behind a gate that already admitted it and writes no refusal of its own: a credential that does
// not resolve reads as the zero actor, which proves no author and so reads no author-private node.
func (s *server) requestReader(r *http.Request) model.Actor {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}
	}
	return actor
}

// everyReader is who a read of the graph answers for when what it reads is kept or sent where
// many readers read it rather than answered to the one person whose request made it. It proves
// no author, so a node reserved for its author is never in what everyone reads, whoever's
// request wrote it. Each path that reads as it does so on purpose, because no single acting
// person is the reader there:
//
//   - an event's payload (commentEventPayload, and messageCorrectionEvent for a message's edit
//     and delete) is appended once and read by every subscriber of the event's topics and every
//     reader of the issue's event log;
//   - a delivery's frame (finishPendingMessageDelivery) is sent to the session it targets and
//     read again by every reader of the conversation, not by the person who wrote the message;
//   - the record of a comment thread a document projects (ProjectMark, through
//     projectThreadMark from reopenCommentAs, editCommentAs and deleteCommentAs, and from
//     commentActionAs and writeComment, which both versions' comment writes run) is written
//     into the document every reader of that document reads;
//   - a comment list (answerCommentList, and the pages of it /api/v2 answers,
//     listIssueCommentsV2 and listArtifactCommentsV2) is kept in listAnswers under its owner and
//     its ETag and handed to the next reader whose request names the same pair, so an answer read
//     for one person would be served to another;
//   - the judgment of the form of The Spec (approvedSpecTexts) reads the approved documents under
//     a root alike for each person whose request or approval it judges, and a reopen keeps its
//     findings as the reason of a request that every reader of the issue reads.
var everyReader = model.Actor{}
