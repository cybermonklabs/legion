package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/messages/{id}",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Read a message's conversation by any message id in it: its root, deliveries and replies. An issue thread follows the issue's read rules. A credential with person scope can read a direct conversation. Other credentials name their session in ?session=. A credential that names a person, including a personal token, gets 403 ACTOR_SESSION_MISMATCH for a session a secrets-broker token proved last for another person. The shared token and a service-account token name no person. The session must be the original recipient, a reply author, or a successor the listener confirms for the original recipient. When the successor check authorizes the read, replaced_session names the original recipient. A short id names only a message the caller may read. A 409 ID_AMBIGUOUS lists only readable messages, and a prefix carried only by unreadable messages answers 404. The event log (GET /api/v1/events/log, GET /api/v2/events) and the events view of /ws/live carry a direct conversation's text too, and hold a credential to the same person rule: one that names a person and lacks the person scope reads there no event of a conversation with a session a secrets-broker token proved last for another person.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&server{Server: apiMoveServer}).getMessageThread(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/messages/{id}"),
	ID:           &core.IdRoute{Kind: "message", NotFound: apicode.NotFound},
	Read:         core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route reads the conversation as it stood at the cut, each message with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: messageRead{}, Params: core.AsOfQuery{}},
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
