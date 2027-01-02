package conversations

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/messages/{id}", Ended: routing.EndedV1,
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Read a message's conversation by any message id in it: its root, deliveries and replies. An issue thread follows the issue's read rules. Of a direct conversation, a message by an agent that the caller may not see is left out, and a message to such an agent shows its first attempt as it was stored, whatever became of it. A credential with person scope can read a direct conversation. Another credential reads it as the session it proves, or as the one named in ?session= where it proves none (400 SESSION_REQUIRED where it names none); a credential that names a person, a personal token among them, naming a session that now acts for another person, or a Legion daemon's session, known or not, is 403 ACTOR_SESSION_MISMATCH unless it proves that session, while the shared token and a service-account token name no person and are not judged so. That session must be its original recipient, a reply author, or a successor the listener confirms for the original recipient. When the successor check authorizes the read, replaced_session names the original recipient. The event log (GET /api/v1/events/log, GET /api/v2/events) and the events view of /ws/live carry a direct conversation's text too, and hold a credential to the same person rule: one that names a person and lacks the person scope reads there no event of a conversation with a session that now acts for another person, unless it proves a session that took part in it.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getMessageThread(arg0, arg1)
	},
	Successor:    core.SuccessorIs(http.MethodGet, "/messages/{id}"),
	ID:           &core.IdRoute{Kind: "comment", NotFound: apicode.NotFound},
	Read:         core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfAnswersForAPI, AtACut: "At a cut the route reads the conversation as it stood at the cut, each message with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:        core.RouteShape{Status: http.StatusOK, Response: messageRead{}, Params: core.AsOfQuery{}},
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
