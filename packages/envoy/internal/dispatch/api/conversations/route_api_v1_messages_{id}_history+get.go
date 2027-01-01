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
	Pattern: "/api/v1/messages/{id}/history",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: fmt.Sprintf("Every body an edit or a delete of this message replaced, newest first, each with the actor that replaced it and the time: {deleted_at, deleted_by, entries: [{body, edited_by, edited_at}]}. Read under GET /api/v1/messages/{id}'s rule: a credential without the person scope reading a direct message names its session in ?session= (400 SESSION_REQUIRED, 403 THREAD_FORBIDDEN). At most %d rows in one answer; ?before=<RFC3339 time> answers the page after, the rows written before it. A message nobody edited or deleted answers an empty list; a delete writes an entry of its own, so a message deleted with no edit lists one, and a deleted message answers the mark with every body empty, since no read of a deleted post gives its text."+
		"\n\n"+
		"GET /api/v2/messages/{id}/corrections succeeds this route. It reads the same correction history and "+
		"uses the same session rule for direct messages. It gives 404 MESSAGE_NOT_FOUND for a missing "+
		"message.",
		contracts.PostHistoryPageLimit,
	),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getMessageHistory(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/messages/{id}/corrections"),
	ID:        &routing.IDRoute{Kind: "message", NotFound: apicode.NotFound},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: asOfPostHistoryAtACut("message")},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: postHistoryRead{}, Params: postHistoryQuery{},
	},
	AbsentFields: []asof.AbsentField{},
})
