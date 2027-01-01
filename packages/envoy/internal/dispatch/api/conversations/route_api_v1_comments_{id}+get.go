package conversations

import (
	"net/http"
	"slices"
	"strconv"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/comments/{id}",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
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
		"delete event omits them.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getComment(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/comments/{id}"),
	ID:        &routing.IDRoute{Kind: "comment", NotFound: apicode.NotFound},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route reads the comment and its thread as they stood at the cut. " + core.AsOfDeletedCommentAtACut, WriteNote: "The comment's anchor block is read through the document service. " + core.DocsCompactionNote},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: conversationkit.CommentRead{}, Params: commentReadQuery{}},
	AbsentFields: slices.Concat(asof.CommentFields("/comment"), asof.CommentFields("/replies/*"), []asof.AbsentField{
		{Pointer: "/comment/anchor_block", Reason: asof.ReasonAnchorBlock},
	}),
})
