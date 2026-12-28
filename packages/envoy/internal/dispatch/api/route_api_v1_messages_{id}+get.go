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
	Description:  "Read a message's conversation by any message id in it: its root, deliveries and replies. An issue thread follows the issue's read rules. A credential with person scope can read a direct conversation. Other credentials name their session in ?session=. That session must be its original recipient, a reply author, or a successor the listener confirms for the original recipient. When the successor check authorizes the read, replaced_session names the original recipient. A short id names only a message the caller may read: a 409 ID_AMBIGUOUS lists no direct message outside the caller's conversations, and a prefix that only such direct messages carry answers 404, as one that nothing carries. Direct-conversation text also reaches authenticated callers through the event view.",
	Handler:      (*server).getMessageThread,
	Successor:    successorIs(http.MethodGet, "/messages/{id}"),
	ID:           &idRoute{Kind: "message", NotFound: apicode.NotFound},
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the conversation as it stood at the cut, each message with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape:        routeShape{Status: http.StatusOK, Response: messageRead{}, Params: asOfQuery{}},
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
