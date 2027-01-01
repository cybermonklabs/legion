package conversations

import (
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/comments/{id}/history",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: fmt.Sprintf("Every body an edit or a delete of this comment replaced, newest first, each with the actor that replaced it and the time: {deleted_at, deleted_by, entries: [{body, edited_by, edited_at}]}. Read by whoever reads the comment, which is any authenticated caller. At most %d rows in one answer; ?before=<RFC3339 time> answers the page after, the rows written before it. A comment nobody edited or deleted answers an empty list; a delete writes an entry of its own, so a comment deleted with no edit lists one, and a deleted comment answers the mark with every body empty, since no read of a deleted post gives its text."+
		" The successor is GET /api/v2/comments/{id}/corrections. Its position is edited_at,id: an RFC3339 "+
		"time and correction ID, separated by a comma. The ID breaks a tie. An invalid position or an after "+
		"above the log’s newest correction returns 400 POSITION_INVALID. A missing comment returns 404 "+
		"COMMENT_NOT_FOUND.",
		contracts.PostHistoryPageLimit,
	),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getCommentHistory(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/comments/{id}/corrections"),
	ID:           &routing.IDRoute{Kind: "comment", NotFound: apicode.NotFound},
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: asOfPostHistoryAtACut("comment")},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: postHistoryRead{}, Params: postHistoryQuery{}},
	AbsentFields: []asof.AbsentField{},
})
