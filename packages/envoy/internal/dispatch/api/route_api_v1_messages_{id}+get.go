package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:       http.MethodGet,
	Pattern:      "/api/v1/messages/{id}",
	Caller:       callerRule{Kind: callerSignedIn},
	Sight:        sightPath,
	Description:  "Read a message's conversation by any message id in it: its root, deliveries and replies. An issue thread follows the issue's read rules. A credential with person scope can read a direct conversation. Other credentials name their session in ?session=; a credential that names a person, a personal token among them, naming a session a secrets-broker token proved last for another person is 403 ACTOR_SESSION_MISMATCH, while the shared token and a service-account token name no person and are not judged so. That session must be its original recipient, a reply author, or a successor the listener confirms for the original recipient. When the successor check authorizes the read, replaced_session names the original recipient. The event log (GET /api/v1/events/log, GET /api/v2/events) and the events view of /ws/live carry a direct conversation's text too, and hold a credential to the same person rule: one that names a person and lacks the person scope reads there no event of a conversation with a session a secrets-broker token proved last for another person.",
	Handler:      (*server).getMessageThread,
	Successor:    successorIs(http.MethodGet, "/messages/{id}"),
	ID:           &idRoute{Kind: "message", NotFound: apicode.NotFound},
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the conversation as it stood at the cut, each message with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:        routeShape{Status: http.StatusOK, Response: messageRead{}, Params: asOfQuery{}},
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
