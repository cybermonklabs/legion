package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
	if canonical, respelled := canonicalUUIDSpelling(r.PathValue(name)); respelled {
		r.SetPathValue(name, canonical)
	}
}

// canonicalUUIDSpelling is value in the canonical spelling and true, where value is a whole uuid
// written in another spelling uuid.Parse reads (canonicalizeUUIDPath), and false for any other
// value.
func canonicalUUIDSpelling(value string) (string, bool) {
	parsed, err := uuid.Parse(value)
	if err != nil {
		return value, false
	}
	canonical := parsed.String()
	return canonical, canonical != value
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
	_, hides := rowsHiddenByHandler[route.Method+" "+route.Pattern]
	return func(w http.ResponseWriter, r *http.Request) {
		canonicalizeUUIDPath(r, "id")
		id, blockID := shortIDs(entry, r)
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
		// The caller is resolved once a request, and so are the projects its credential reads
		// (withRequestViewer): every layer below and the handler read both.
		r = r.WithContext(withRequestViewer(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human}), actor))
		// Who asks: the acting person decides which items a prefix may name at all, since an
		// item reserved for another author is no candidate (refs.ResolvePrefix), and so do the
		// projects the request's credential reads (refs.Viewer.Projects), read here once for the
		// request through requestViewer, which answers every later read of them on the request
		// from this one, and, on a route whose handler hides a row of no project its caller may
		// not read (rowsHiddenByHandler), the rule of that row's conversation
		// (refs.Viewer.Conversations); and whether a direct message's first line is listed among
		// the candidates: a person reads any, and a bearer the conversations the session it names
		// in ?session= is in, the claim the message routes already read. A route the decoder reads
		// names the session it decoded (requestSession, R4); every other route reads it off the
		// raw query, as it always did.
		projects, err := s.requestViewer(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		viewer := refs.Viewer{Human: human, Session: requestSession(r), Origins: s.deps.Origins, Projects: projects, Conversations: hides}
		missing, err := s.resolveShortIDs(r.Context(), s.deps.Store.Pool, entry, r, r.SetPathValue, id, blockID, actor.Recorded(), viewer)
		switch {
		case err != nil:
			s.writeIDPrefixError(w, r, err)
		case missing != nil:
			s.writeHandlerError(w, r, missing)
		default:
			handler(w, r)
		}
	}
}

// shortIDs are the values of path the prefix layer looks up for a route whose IDs column is
// entry: its {id} where the route resolves a kind, and its {block_id} where it resolves blocks,
// each only where it is an id written short (mentions.IsIDPrefix), and "" otherwise.
func shortIDs(entry idRoute, path pathValues) (id, blockID string) {
	if entry.Kind != "" {
		if value := path.PathValue("id"); mentions.IsIDPrefix(value) {
			id = value
		}
	}
	if entry.Blocks {
		if value := path.PathValue("block_id"); mentions.IsIDPrefix(value) {
			blockID = value
		}
	}
	return id, blockID
}

// resolveShortIDs is the prefix layer's decision for one path, read on q: it writes the whole id
// each of id and blockID names over the path's value through set, and answers the 404 the route
// answers a prefix nothing carries (prefixNotFound), or the error it cannot go on from: the 409 of
// a prefix two items or more carry (*refs.ErrPrefixAmbiguous), or a read that failed. The write
// (resolveIDPrefixes) and a capability check (resolveStepPrefixes) both decide by it.
func (s *server) resolveShortIDs(
	ctx context.Context,
	q queryer,
	entry idRoute,
	path pathValues,
	set func(name, value string),
	id, blockID string,
	who model.Actor,
	viewer refs.Viewer,
) (*apiError, error) {
	if id != "" {
		scope := refs.Scope{}
		if entry.WithinIssue {
			scope.IssueKey = path.PathValue("key")
		}
		if missing, err := s.resolvePathValue(ctx, q, set, "id", entry.Kind, scope, id, who, viewer, itemNotFound(entry, id)); missing != nil || err != nil {
			return missing, err
		}
	}
	if blockID == "" {
		return nil, nil
	}
	// A block id is unique within its document alone, so it is matched among the blocks of the
	// document the {id} names, read under the id the step above left there. An {id} that is no
	// document's names no blocks to match among, and the route answers for that {id} rather than
	// for its block; so does the {id} of a document of a project the caller does not read
	// (documentsHidden), so that the lookup tells such a caller nothing of the document's blocks.
	document, err := documentRefKey(ctx, q, path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	// The hidden set is read and keyed by the document's canonical id, whichever spelling the path
	// wrote it in (postgresUUID).
	canonical, spelled := postgresUUID(path.PathValue("id"))
	if document == "" || !spelled {
		return nil, nil
	}
	hidden, err := documentsHidden(ctx, q, documentProjectsByID, []string{canonical}, func(context.Context) (model.Viewer, error) {
		return viewer.Projects, nil
	})
	if err != nil || hidden[canonical] {
		return nil, err
	}
	return s.resolvePathValue(ctx, q, set, "block_id", "block", refs.Scope{Document: document}, blockID, who, viewer, prefixNotFound{code: entry.BlockNotFound})
}

// resolveStepPrefixes is the prefix layer's rule for a planned step (resolveShortIDs, the
// decision resolveIDPrefixes makes), read on the check's transaction q: it writes the whole id a
// short id of step's path names over that value, and answers readable false for a prefix no item
// the caller may see carries, where the call is answered its route's 404, and the 409 of a prefix
// two items or more carry as its error. The call names no session in its query, so a direct
// message's first line is listed as for a bearer that names none.
func (s *server) resolveStepPrefixes(ctx context.Context, q queryer, caller ruleCaller, step *ruleStep) (readable bool, err error) {
	route := step.route
	if route.IDs == nil {
		return true, nil
	}
	resolved := make(stepPath, len(wildcardNames(route.Pattern)))
	for _, name := range wildcardNames(route.Pattern) {
		resolved[name] = step.path.PathValue(name)
	}
	step.path = resolved
	if canonical, respelled := canonicalUUIDSpelling(resolved["id"]); respelled {
		resolved["id"] = canonical
	}
	id, blockID := shortIDs(*route.IDs, resolved)
	if id == "" && blockID == "" {
		return true, nil
	}
	_, hides := rowsHiddenByHandler[route.Method+" "+route.Pattern]
	viewer := refs.Viewer{Human: caller.human, Origins: s.deps.Origins, Projects: caller.viewer, Conversations: hides}
	set := func(name, value string) { resolved[name] = value }
	missing, err := s.resolveShortIDs(ctx, q, *route.IDs, resolved, set, id, blockID, caller.actor.Recorded(), viewer)
	return missing == nil && err == nil, err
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

// resolvePathValue writes the whole id the prefix of an id of kind names within scope for who
// over the path value `name` through set, and answers the 404 the route answers where none
// carries it (notFound), or the error wholeID cannot resolve it through. notFound is its 404, or
// none, either for the route that answers no 404 for an id it does not hold (NoNotFound) or for a
// value that can start no uuid (itemNotFound), the value then left as written for the handler to
// answer for. It is the one caller of wholeID that has a route code, so it is the one that makes
// a 404.
func (s *server) resolvePathValue(
	ctx context.Context,
	q queryer,
	set func(name, value string),
	name, kind string,
	scope refs.Scope,
	prefix string,
	who model.Actor,
	viewer refs.Viewer,
	notFound prefixNotFound,
) (*apiError, error) {
	whole, err := s.wholeID(ctx, q, kind, scope, prefix, who, viewer)
	if err != nil {
		return nil, err
	}
	if whole == "" {
		if notFound.none {
			return nil, nil
		}
		message := notFound.message
		if message == "" {
			message = fmt.Sprintf("no %s whose id starts with %q", kind, prefix)
		}
		return &apiError{code: notFound.code, message: message}, nil
	}
	set(name, whole)
	return nil, nil
}

// wholeID is the whole id prefix names within scope, among the items who may see, read on q, and
// "" for a prefix none of them carries, which each caller answers for itself: the prefix layer
// with the 404 its route answers for a whole id of that kind (resolvePathValue), and the reference
// reads by leaving the reference as written. An error is the answer the caller has to write rather
// than one it can go on from, and writeIDPrefixError writes it: the 409 of a prefix two items or
// more carry, or a database that could not be read.
func (s *server) wholeID(
	ctx context.Context,
	q queryer,
	kind string,
	scope refs.Scope,
	prefix string,
	who model.Actor,
	viewer refs.Viewer,
) (string, error) {
	candidate, err := refs.ResolvePrefix(ctx, q, who, kind, scope, prefix, viewer)
	switch {
	case err == nil:
		return candidate.ID, nil
	case errors.Is(err, pgx.ErrNoRows):
		return "", nil
	}
	return "", err
}

// writeIDPrefixError writes what wholeID could not resolve a prefix through, as writeHandlerError
// writes every error: the 409 of a prefix two items or more carry, listing them with the trees r
// asked for (writeAmbiguousID), and otherwise the 500 of a database that could not be read.
func (s *server) writeIDPrefixError(w http.ResponseWriter, r *http.Request, err error) {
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
// message delivery's accept (loadComment, loadMessage).
func itemNotFound(entry idRoute, prefix string) prefixNotFound {
	if entry.NoNotFound || !refs.CanStartUUID(prefix) {
		return prefixNotFound{none: true}
	}
	return prefixNotFound{code: entry.NotFound, message: entry.NotFoundMessage}
}

// documentRefKey is the ref_key of the document id names, read on q, the address refs.Scope holds
// a document under; "" for an id that is no uuid or that no document has, which is an id the route
// behind this is about to refuse anyway.
//
// The id is the one this layer canonicalized a step earlier (canonicalizeUUIDPath), so it is
// sent as it stands, and the parse here decides one thing only: whether the value is an id at
// all, since a value that is none names no document.
func documentRefKey(ctx context.Context, q queryer, id string) (string, error) {
	if _, err := uuid.Parse(id); err != nil {
		return "", nil
	}
	var refKey string
	if err := q.QueryRow(ctx, `select ref_key from artifacts where id = $1::uuid`, id).Scan(&refKey); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("read the document %s a block prefix is matched within: %w", id, err)
	}
	return refKey, nil
}
