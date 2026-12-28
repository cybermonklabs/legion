package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/messages/{id}/blocks",
	Caller:      callerRule{Kind: callerSignedIn},
	Sight:       sightPath,
	Description: "A message's current blocks in body order: {item, indexed, blocks: [{id, type, text, ref, from, to, embedding}]}, item the message's graph node, from and to UTF-16 code units into its stored body, ref under the message's address (a direct message's under what it was sent to, dispatch://agent/<session>/message/<id> or dispatch://role/<role>/message/<id>), embedding where meaning search stands on the block (embedded, pending, or none while no window covers it). Read under GET /api/v1/messages/{id}'s rule: a credential without the person scope reading a direct message names its session in ?session= (400 SESSION_REQUIRED, 403 THREAD_FORBIDDEN). While the message is owed a block index, indexed is false and blocks empty; the read writes nothing.",
	Handler:     (*server).getMessageBlocks,
	Successor:   deletedFor(http.MethodGet, "/messages/{id}?include=blocks"),
	ID:          &idRoute{Kind: "message", NotFound: apicode.NotFound},
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: displaymodel.ItemBlocks{}},
})
