package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text/mentions"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// writeAmbiguousID refuses an id written as a prefix two items or more carry, listing them for
// the caller to choose between or to write more of the id. It is writeAmbiguousTarget's shape -
// {error, code, candidates} under a 409 - because it is the same kind of answer: the request
// named something the server cannot narrow to one thing, and the caller picks. The page that
// lists the candidates is the dashboard's, rendered from this answer; there is no route of its
// own to read them from.
//
// A caller that asked for the trees (wantsDisplayTrees) is given each candidate's first line with
// its tree beside it, as every other stored text is given, read in the mode of the text it was cut
// from (texttrees.ModeOfKind). A document's first line is its file's name, which the dashboard
// draws as the characters it is, so it has none. A first line is a cut, which the table holds no
// row of, so the ten candidates at most are read where they stand (shapeBuilt). A first line is
// read by the rule it was cut by (refs.Candidate.FirstLinePiece): an item's line that starts at
// its body's first byte as the whole text it starts, and a document block's, cut from inside its
// document's markdown, or an item's that starts past its body's first byte, as a piece, so a
// U+FEFF it starts with is read as the character it is there (pmdoc.PieceMarkdown).
func writeAmbiguousID(w http.ResponseWriter, r *http.Request, ambiguous *refs.ErrPrefixAmbiguous) {
	candidates := ambiguous.Candidates
	shapeBuilt(wantsDisplayTrees(r), func(reader *displayTreeReader) {
		for index := range candidates {
			if candidate := &candidates[index]; candidate.Kind != "artifact" {
				reader.firstLineIn(texttrees.ModeOfKind(candidate.Kind), &candidate.FirstLineTree, candidate.FirstLine, candidate.FirstLinePiece)
			}
		}
	})
	code, status := refusalPair(r, apicode.IDAmbiguous)
	WriteJSON(w, status, map[string]any{
		"error":      ambiguous.Error(),
		"code":       code,
		"candidates": candidates,
	})
}

// canonicalizeUUIDPath rewrites the path value `name`, where it is a whole uuid written in one
// of the other spellings uuid.Parse reads - `urn:uuid:<uuid>`, the braced one, and 32 hex
// digits - to the canonical spelling. It is the one place the spelling of a path id is decided:
// the prefix layer runs it for every route that takes an id, ahead of the scope checks, and
// every reader behind it parses the value as it stands (requireUUIDPath, getBroadcast,
// sessionGroupID, documentRefKey), so the check that decides whether a write is the caller's to
// make and the handler that then makes it cannot disagree about which object the path named
// (project_scope.go).
//
// Such a value is no id written short (mentions.IsIDPrefix refuses its colons, braces, and a whole
// uuid alike), so without this it would reach a `::uuid` column as the caller spelled it.
// Postgres reads the braced and 32-digit spellings and refuses `urn:uuid:` ("invalid input
// syntax for type uuid"), so that one address, which this server reads, would answer 500 where
// the canonical spelling gets the route's own answer. A value that is no uuid at all is left
// alone, and answered as written, for the route to refuse.
func canonicalizeUUIDPath(r *http.Request, name string) {
	value := r.PathValue(name)
	parsed, err := uuid.Parse(value)
	if err != nil {
		return
	}
	if canonical := parsed.String(); canonical != value {
		r.SetPathValue(name, canonical)
	}
}

// resolveIDPrefixes rewrites a route's {id}, and the {block_id} of a document block, from an id
// written short to the whole id it names, before anything behind it reads that value: register
// wraps it around every route outside the two scope checks, so the check that decides whether a
// write is the caller's to make and the handler that then makes it read one value and cannot
// disagree about which object the path named (project_scope.go). What each route's wildcards
// name, which routes name none of the five kinds, and what 404 each route answers for an id it
// does not hold is the route's IDs column, which a route file fills from its declaration's ID; a
// route whose pattern carries no id is returned unwrapped and pays nothing.
//
// A value that is no id written short (mentions.IsIDPrefix — at least eight hex digits and hyphens,
// never a whole uuid) is left as written with no query, so a whole id, a slug, a numbered id, a
// seven-character stub and a block id such as b1 or ship_it cost nothing and get the answer they
// always got, the 400 of a route that parses its id included. The one such value this does
// rewrite is a whole uuid an {id} spells another of uuid.Parse's ways, which is rewritten to the
// canonical spelling for every route that takes an id, one that resolves no prefix included:
// that rewrite is the whole of this layer's work there, a parse and at most one SetPathValue
// before the scope checks, with no query and no actor resolved (canonicalizeUUIDPath).
//
// A value that is one is looked for among the items of its kind, within the owner the route
// names — the issue of /issues/{key}/messages/{id}, the document of
// /artifacts/{id}/blocks/{block_id} — and otherwise among every item of the kind, the same set
// a whole id is looked for in, less every item the caller's projects leave out before the
// matches are counted (refs.Viewer.Projects); the route then
// applies its own rule to the item resolved, the direct-message guard and the project check
// included. One match rewrites the value (SetPathValue). A prefix two items or more carry is 409
// ID_AMBIGUOUS. One nothing carries is the 404 that route answers for a whole id of its kind that
// names no item (idRoute.NotFound), so a short id fails where a whole one fails; the one route
// that answers no 404 for an id it does not hold keeps that answer (idRoute.NoNotFound). Either
// way the handler never runs, which is where this differs from a whole id on a request that is
// malformed besides: the whole id would reach the handler and be refused for that other reason
// first, and the prefix is refused here.
//
// Nothing is read for a caller that did not authenticate: every route with an id in its path is
// an authenticated one, and its refusal is written further in, by the keyed layer for a keyed
// write and by the handler for any other.
func (s *server) resolveIDPrefixes(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if route.IDs == nil {
		return handler
	}
	entry := *route.IDs
	return func(w http.ResponseWriter, r *http.Request) {
		canonicalizeUUIDPath(r, "id")
		var id, blockID string
		if entry.Kind != "" {
			if value := r.PathValue("id"); mentions.IsIDPrefix(value) {
				id = value
			}
		}
		if entry.Blocks {
			if value := r.PathValue("block_id"); mentions.IsIDPrefix(value) {
				blockID = value
			}
		}
		// Nothing to look up: a value that is no id written short, and every value of a row that
		// resolves nothing, whose Kind is empty and Blocks false. For either, the canonicalized
		// id is the whole of this layer's work, with no query and no actor resolved.
		if id == "" && blockID == "" {
			handler(w, r)
			return
		}
		actor, human, err := s.optionalActor(r)
		if err != nil {
			handler(w, r)
			return
		}
		// The caller is resolved once a request, and so is what it sees, carried on the request
		// (requestViewerOf, withRequestViewer), which the sight gate behind and every read below
		// read from this one: a prefix of a row the caller does not see is no candidate, so it
		// matches nothing, as an id nobody holds does, and a prefix that row shares with one the
		// caller sees names that one.
		r = r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human}))
		r, seen, resolved, err := s.requestViewerOf(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		// Who asks: the acting person decides which items a prefix may name at all, since an
		// item reserved for another author is no candidate (refs.ResolvePrefix), and so does what
		// the caller sees (refs.Viewer.Projects, the viewer read above); and whether a direct
		// post's first line is listed among the candidates: a person reads any, and every other
		// caller the conversations of the session the read by id reads it as, the one its
		// ?session= names, else the one its credential proves (admitsDirectPostRead). A route the
		// decoder reads names the session it decoded (requestSession, R4); every other route reads
		// it off the raw query, as it always did.
		who := actor.Recorded()
		session := requestSession(r)
		if session == "" && actor.Credential != nil {
			session = actor.Credential.Session
		}
		viewer := refs.Viewer{Human: human, Session: session, Origins: s.deps.Origins, Projects: seen}
		if !resolved || viewerSeesEveryRow(seen) {
			viewer.Projects = *model.ServerViewer
		}
		if id != "" {
			scope := refs.Scope{}
			if entry.WithinIssue {
				scope.IssueKey = r.PathValue("key")
			}
			if !s.resolvePathValue(w, r, "id", entry.Kind, scope, id, who, viewer, itemNotFound(entry, id)) {
				return
			}
		}
		if blockID != "" {
			// A block id is unique within its document alone, so it is matched among the
			// blocks of the document the {id} names, read under the id the step above left
			// there. An {id} that is no document's, or a document the caller does not see
			// (documentRefKey holds it to access.DocumentClause, the one rule of a document's
			// sight), names no blocks to match among, and the route answers for that {id} rather
			// than for its block, so the lookup tells such a caller nothing of the document's
			// blocks.
			document, err := s.documentRefKey(r.Context(), r.PathValue("id"), viewer.Projects)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if document != "" {
				scope := refs.Scope{Document: document}
				if !s.resolvePathValue(w, r, "block_id", "block", scope, blockID, who, viewer, prefixNotFound{code: entry.BlockNotFound}) {
					return
				}
			}
		}
		handler(w, r)
	}
}

// prefixNotFound is what a route answers a prefix nothing carries: the 404 of code, in message
// where the route declares words of its own (idRoute.NotFoundMessage) and else in the words that
// name the prefix, or none at all where none is set, the value then left as written for the
// handler to answer for.
type prefixNotFound struct {
	code    apicode.Code
	message string
	none    bool
}

// resolvePathValue rewrites the path value `name`, written as the prefix of an id of kind, to
// the whole id it names within scope for who, and reports whether the request may go on: false
// once it has written the answer itself. notFound is what this route answers for an id of that
// kind it does not hold: its 404, or none, either for the route that answers no 404 for one
// (NoNotFound) or for a value that can start no uuid (itemNotFound), the value then left as
// written for the handler to answer for. It is the one caller of wholeID that has a route code,
// so it is the one that writes a 404.
func (s *server) resolvePathValue(
	w http.ResponseWriter,
	r *http.Request,
	name, kind string,
	scope refs.Scope,
	prefix string,
	who model.Actor,
	viewer refs.Viewer,
	notFound prefixNotFound,
) bool {
	whole, err := s.wholeID(r, kind, scope, prefix, who, viewer)
	if err != nil {
		s.writeIDPrefixError(w, r, err)
		return false
	}
	if whole == "" {
		if notFound.none {
			return true
		}
		message := notFound.message
		if message == "" {
			message = fmt.Sprintf("no %s whose id starts with %q", kind, prefix)
		}
		writeError(w, r, notFound.code, message)
		return false
	}
	r.SetPathValue(name, whole)
	return true
}

// wholeID is the whole id prefix names within scope, among the items who may see, and "" for a
// prefix none of them carries, which each caller answers for itself: the prefix layer with the
// 404 its route answers for a whole id of that kind (resolvePathValue), and the reference reads
// by leaving the reference as written. An error is the answer the caller has to write rather than
// one it can go on from, and writeIDPrefixError writes it: the 409 of a prefix two items or more
// carry, or a database that could not be read. The 409 lists each candidate's first line, so where
// refs left out a direct post's for viewer's session, the prefix is read again with the
// conversations admitted whose session's successor the listener confirms that session as
// (withConfirmedSuccessors).
func (s *server) wholeID(
	r *http.Request,
	kind string,
	scope refs.Scope,
	prefix string,
	who model.Actor,
	viewer refs.Viewer,
) (string, error) {
	candidate, err := refs.ResolvePrefix(r.Context(), s.deps.Store.Pool, who, kind, scope, prefix, viewer)
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguous) {
		ctx, confirmed, confirmErr := s.withConfirmedSuccessors(r, viewer, ambiguous.Candidates)
		if confirmErr != nil {
			return "", confirmErr
		}
		if confirmed {
			candidate, err = refs.ResolvePrefix(ctx, s.deps.Store.Pool, who, kind, scope, prefix, viewer)
		}
	}
	switch {
	case err == nil:
		return candidate.ID, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	}
	return "", err
}

// withConfirmedSuccessors is r's context carrying the session of each direct conversation among
// candidates where the listener confirms the session viewer reads as as that session's successor,
// by the read by id's own check (inDirectConversation), and whether it carries any. It asks only of
// a candidate refs left the first line out of for that session (a comment candidate with an empty
// first line that is not deleted), which is a post whose session is not the caller and in whose
// conversation the caller wrote nothing, and once for each such conversation's session. The
// listener is asked here, before any transaction opens. A check that fails leaves that post's line
// out, as refs left it, and is logged: the 409 lists the candidates either way, and fails closed.
func (s *server) withConfirmedSuccessors(r *http.Request, viewer refs.Viewer, candidates []refs.Candidate) (context.Context, bool, error) {
	ctx := r.Context()
	if viewer.Human || viewer.Session == "" {
		return ctx, false, nil
	}
	asked := map[string]bool{}
	confirmed := false
	for _, candidate := range candidates {
		if candidate.Kind != "comment" || candidate.FirstLine != "" || candidate.DeletedAt != nil {
			continue
		}
		direct, owner, head, found, err := s.directPostOwner(ctx, candidate.ID)
		if err != nil {
			return nil, false, err
		}
		if !found || !direct || owner == nil || asked[*owner] {
			continue
		}
		asked[*owner] = true
		_, successor, err := s.inDirectConversation(r, owner, head, viewer.Session)
		if err != nil {
			slog.Warn("dispatch: ask the listener whether an id prefix's caller succeeds a direct post's session; the post's first line stays out of the ambiguous answer",
				"post", candidate.ID, "error", err)
			continue
		}
		if successor {
			ctx = refs.WithConfirmedSuccessorOf(ctx, *owner)
			confirmed = true
		}
	}
	return ctx, confirmed, nil
}

// writeIDPrefixError writes what wholeID could not resolve a prefix through: the 409 of a prefix
// two items or more carry, listing them with the trees r asked for (writeAmbiguousID), and
// otherwise the 500 of a database that could not be read.
func (s *server) writeIDPrefixError(w http.ResponseWriter, r *http.Request, err error) {
	var ambiguous *refs.ErrPrefixAmbiguous
	if errors.As(err, &ambiguous) {
		writeAmbiguousID(w, r, ambiguous)
		return
	}
	s.writeHandlerError(w, r, err)
}

// itemNotFound is the answer an item prefix that names nothing gets on the route entry
// describes: the route's own 404 where the value can start a uuid, and none where it cannot or
// where the route answers no 404 for an id it does not hold (NoNotFound).
//
// A value mentions.IsIDPrefix accepts can still be no prefix of any id: one longer than a uuid, or
// one writing a hyphen where a uuid has a hex digit — `a061-e3f2-…`, the spelling with a hyphen
// after every four digits, which Postgres reads as a whole uuid and Go's uuid.Parse refuses. Such
// a value matches nothing because it can start no id, not because no item carries it, so it is
// left as written and the route reads it as it always did; refs.ResolvePrefix answers both as no
// match, and refs.CanStartUUID is the rule its uuidRange tells the two apart by.
//
// Which of the two parsers reads that spelling is the handler's. A handler that parses its id in
// Go before it reads a row refuses it: with 400 <KIND>_ID_INPUT (requireUUIDPath, parseAskID) on
// every /api/v1 ask route, on a comment's and a message's reads, edit and delete, and on a
// comment's resolve, accept, reject, reopen and follow; with 404 ARTIFACT_NOT_FOUND on a document
// route that reads the artifact by id (parseArtifactID). A handler that sends the value to its
// query as written reads it as the row it names, as the project check behind this layer does
// (project_scope.go): a comment's and a message's delivery retry and reply, and a
// message delivery's accept (loadComment).
func itemNotFound(entry idRoute, prefix string) prefixNotFound {
	if entry.NoNotFound || !refs.CanStartUUID(prefix) {
		return prefixNotFound{none: true}
	}
	return prefixNotFound{code: entry.NotFound, message: entry.NotFoundMessage}
}

// documentRefKey is the ref_key of the document id names, the address refs.Scope holds a
// document under; "" for an id that is no uuid, that no document has, or whose document the
// caller does not see (reads, by access.DocumentClause; one that reads every project, All, holds
// none), which is an id the route behind this is about to refuse anyway.
//
// The id is the one this layer canonicalized a step earlier (canonicalizeUUIDPath), so it is
// sent as it stands, and the parse here decides one thing only: whether the value is an id at
// all, since a value that is none names no document.
func (s *server) documentRefKey(ctx context.Context, id string, reads model.Viewer) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", nil
	}
	statement, args := `select ref_key from artifacts a where a.id = $1::uuid`, []any{id}
	if !reads.All {
		statement += ` and ` + access.DocumentClause("a", "$2")
		args = append(args, access.VisibilityArgument(reads))
	}
	var refKey string
	if err := s.deps.Store.Pool.QueryRow(ctx, statement, args...).Scan(&refKey); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("read the document %s a block prefix is matched within: %w", id, err)
	}
	return refKey, nil
}
