package api

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/messages/{id}",
	Auth:        authAny,
	Sight:       sightPath,
	Description: "Read a message's conversation by any message id in it: its root, deliveries and replies. An issue thread follows the issue's read rules. A credential with person scope can read a direct conversation. Other credentials name their session in ?session=. That session must be its original recipient, a reply author, or a successor the listener confirms for the original recipient. When the successor check authorizes the read, replaced_session names the original recipient. Direct-conversation text also reaches authenticated callers through the event view.",
	Handler:     (*server).getMessageThread,
	Successor:   successorIs(http.MethodGet, "/messages/{id}"),
	// A message, by any id in its conversation. The issue form names an owner, so a prefix of
	// it is looked for among that issue's messages alone; the owner-free forms look among
	// every message, a direct conversation's included. The read answers NOT_FOUND.
	ID:    &idRoute{Kind: "message", NotFound: apicode.NotFound},
	Read:  readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route reads the conversation as it stood at the cut, each message with the text that it had then. " + asOfDeletedMessageAtACut},
	Shape: routeShape{Status: http.StatusOK, Response: messageRead{}, Params: asOfQuery{}},
	// A post gives no ask's wording: a comment gives only the id of the ask whose thread holds it,
	// and the text of the block that a reply names, a part of an ask too, is left out at every cut.
	AbsentFields: slices.Concat(asof.MessageFields("/message"), asof.MessageFields("/replies/*")),
})
