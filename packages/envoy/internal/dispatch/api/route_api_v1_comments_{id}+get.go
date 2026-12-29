package api

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/comments/{id}",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "Read one comment with its thread." +
		" With delivery_session, delivery_target and delivery_attempt, a broker-authenticated session can read " +
		"replaced_session for its confirmed role handover. Pending settlement returns a retryable 503. A principal " +
		"mismatch, an older listener that lacks the successor endpoint, and historical reads omit replaced_session." +
		" A comment read or event has reply_block when the reply names a comment block or an ask part. " +
		"Otherwise reply_block is null. Its fields include node, ref, block_id, text and removed. text is an " +
		"excerpt limited to " + strconv.Itoa(refs.BlockExcerptRunes) + " characters. The excerpt ends before any reference that crosses the cut. If " +
		"the block is no longer in the current revision, removed is true and text is its last excerpt. " +
		"reply_block includes the stored quote and occurrence if the reply quotes the block. If the answered " +
		"post is deleted, new reads and events omit the quote and occurrence and set reply_block.deleted_at. " +
		"Event payloads written before that deletion keep their excerpt and quote fields. A reply’s own " +
		"delete event omits them." +
		" A comment on a document, a reply in its thread included, is held to the document's project, as the " +
		"document's own comment list is: where the caller does not read that project, the route answers 404 " +
		"NOT_FOUND, as for an id no comment holds. A token is held to the projects it reads itself, not to the " +
		"projects its person reads at a browser. The caller's access is read as it stands today, also for a " +
		"read at a cut.",
	Handler:   (*server).getComment,
	Successor: successorIs(http.MethodGet, "/comments/{id}"),
	ID:        &idRoute{Kind: "comment", NotFound: apicode.NotFound},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the comment and its thread as they stood at the cut. " + asOfDeletedCommentAtACut, WriteNote: "The comment's anchor block is read through the document service. " + docsCompactionNote},
	Shape:     routeShape{Status: http.StatusOK, Response: commentRead{}, Params: commentReadQuery{}},
	AbsentFields: slices.Concat(asof.CommentFields("/comment"), asof.CommentFields("/replies/*"), []asof.AbsentField{
		{Pointer: "/comment/anchor_block", Reason: asof.ReasonAnchorBlock},
	}),
})
