package conversations

import (
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/messages/{id}",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Read one message with its deliveries and replies.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getMessage(arg0, arg1)
	},
	Successor:    core.DeletedFor(http.MethodGet, "/messages/{id}"),
	ID:           &core.IdRoute{Kind: "message", WithinIssue: true, NotFound: apicode.NotFound},
	Read:         core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route reads the message and its replies as they stood at the cut, each with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: messageRead{}, Params: core.AsOfQuery{}},
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
