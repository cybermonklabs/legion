package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var routePatchV1MessagesId = core.DeclareRoute(core.RouteDecl{
	OwnerRules: []store.OwnerRule{store.OwnerWritesTextReferences, store.OwnerStatesDerivedGraph},
	Method:     http.MethodPatch,
	Pattern:    "/api/v1/messages/{id}",
	Caller:     core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:      core.SightPathForAPI,
	Description: "Edit an issue message's body: its author alone (403 NOT_AUTHOR). A session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing, as the comment edit reads it. The body it replaces is kept and GET /api/v1/messages/{id}/history reads it; the block ids follow the text, since no editor carries them through the edit. A message of a closed issue is edited too. A message of a conversation with no issue is 409 NOT_AN_ISSUE_MESSAGE, and a deleted message 409 POST_DELETED." +
		"\n\n" +
		"PATCH /api/v2/messages/{id} succeeds this route and uses the same edit. The v2 route gives 404 " +
		"MESSAGE_NOT_FOUND for a missing message.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).editMessage(arg0, arg1)
	},
	Reread: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&server{Server: apiMoveServer}).rereadMessage(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPatch, "/messages/{id}"),
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Kind: "message", NotFound: apicode.NotFound},
	HidesRow:   core.MissingRowV1,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: model.Message{}, Request: editMessageInput{}},
})
