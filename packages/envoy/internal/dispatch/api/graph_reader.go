package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	return actor.Recorded(), true
}

// actingViewer is actingReader beside what the request's caller may read now: the viewer the
// sight gate resolved and carried (viewerOf), else access.Resolve over the live credential
// optionalActor resolved, which Recorded drops. The recorded actor is what a read compares an
// item's author with (refs' visibility registry), and the viewer is the projects the credential
// reads (access.ProjectClause), so a read that binds both answers no item its author keeps to
// themselves and no item of a project the caller may not read. The viewer is read with no cut
// (viewerOf), so a read at a past time holds its items to today's access. A credential that does
// not resolve is refused as actingReader refuses it, and a viewer that cannot be read is a failed
// read.
func (s *server) actingViewer(w http.ResponseWriter, r *http.Request) (model.Actor, model.Viewer, bool) {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	viewer, err := s.viewerOf(r, actor)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return model.Actor{}, model.Viewer{}, false
	}
	return actor.Recorded(), viewer, true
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
// now, it writes refuse's answer, the answer of documents that do not exist, and answers false. The
// caller is the request's own credential as optionalActor resolves it, read through access.Resolve
// (viewerOf): a personal token or a broker token is held to what it reads, never to what its person
// reads at a browser. A credential that does not resolve is refused first, as actingViewer refuses
// it, before anything of the path is read: so it gets the same 401 or 503 whether the document,
// issue or project the path names exists or not, and never a handler's refusal of its input that a
// missing target would get and an existing one would not. A path that resolves to no project - a
// file of an agent's conversation, which no project owns, or a document, an issue or a project that
// no row holds - is the handler's to answer, as it always was. resolve reads the rows as they stand
// now (asof.WithoutCut), since nothing moves a document between projects and the viewer is today's
// (viewerOf). A failed read of the project is a 500. The request it answers carries the caller it
// resolved (withResolvedCaller), so the handler resolves none again. withinSeenDocument asks it for
// every route whose path names a document.
func (s *server) readsDocumentProjectOf(w http.ResponseWriter, r *http.Request, resolve projectResolver, refuse http.HandlerFunc) (*http.Request, bool) {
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
	viewer, err := s.viewerOf(r, caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return r, false
	}
	if !viewerReads(viewer, project) {
		refuse(w, r)
		return r, false
	}
	return r, true
}

func viewerReads(viewer model.Viewer, project string) bool {
	return viewer.All || slices.Contains(viewer.Sees, project)
}

// callerViewer is the projects the caller of a request a gate already admitted may read now
// (viewerOf), for a helper that writes no refusal of its own. It resolves that caller again on a
// context its access-log line is masked from (accesslog.Detached), as a socket's heartbeat does
// (whileCallerResolves): the line names the caller the request was admitted as, and a bearer's
// second resolution would otherwise replace the session its write named with the token alone.
func (s *server) callerViewer(r *http.Request) (model.Viewer, error) {
	caller, _, err := s.optionalActor(r.WithContext(accesslog.Detached(r.Context())))
	if err != nil {
		return model.Viewer{}, err
	}
	return s.viewerOf(r, caller)
}

// viewerOf resolves the caller's present access: the viewer the sight gate resolved for r's caller
// and carried on its context, else access.Resolve over caller (viewerAt).
func (s *server) viewerOf(r *http.Request, caller model.Actor) (model.Viewer, error) {
	return s.viewerAt(r.Context(), caller)
}

// viewerAt is viewerOf for a helper that holds the request's context alone: the viewer the sight
// gate carried on ctx (viewerFromErr), so a request resolves its caller's viewer once, else
// access.Resolve over caller. A context carrying a promise of that viewer (viewerCell) resolves it
// here, at this first read, and a resolve that failed is answered as a failed read, not as a viewer
// that sees nothing: every read held to this viewer would otherwise answer its caller the rows of
// nobody. WithoutCut keeps the pool from binding the resolution query to a past cut;
// VisibleProjectsSQL also names public.projects explicitly so other callers of Resolve read present
// projects even under a cut. A context no gate carried a viewer on, a socket's heartbeat among them
// (whileCallerResolves), resolves afresh.
func (s *server) viewerAt(ctx context.Context, caller model.Actor) (model.Viewer, error) {
	if viewer, held, err := viewerFromErr(ctx); err != nil || held {
		return viewer, err
	}
	return access.Resolve(asof.WithoutCut(ctx), s.deps.Store.Pool, caller)
}

// requestReader is the credential actingReader resolves, for a helper that holds the request
// behind a gate that already admitted it and writes no refusal of its own: a credential that does
// not resolve reads as the zero actor, which proves no author and so reads no author-private node.
func (s *server) requestReader(r *http.Request) model.Actor {
	actor, _, err := s.optionalActor(r)
	if err != nil {
		return model.Actor{}
	}
	return actor.Recorded()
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
