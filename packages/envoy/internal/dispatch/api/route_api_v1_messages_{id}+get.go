package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/messages/{id}",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Read a message's conversation by any message id in it: its root, deliveries and replies. An issue thread follows the issue's read rules. A credential with person scope can read a direct conversation. Other credentials name their session in ?session=. That session must be its original recipient, a reply author, or a successor the listener confirms for the original recipient. When the successor check authorizes the read, replaced_session names the original recipient. Direct-conversation text also reaches authenticated callers through the event view.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).getMessageThread(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/messages/{id}"),
	ID:           &routing.IDRoute{Kind: "message", NotFound: apicode.NotFound},
	Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route reads the conversation as it stood at the cut, each message with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: messageRead{}, Params: core.AsOfQuery{}},
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
