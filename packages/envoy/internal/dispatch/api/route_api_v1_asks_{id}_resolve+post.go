package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/asks/{id}/resolve",
	Auth:    authAny,
	Sight:   sightPath,
	Description: "Retract or resolve an ask without answering it (kind retracted or resolved). " +
		"A closed issue returns 409 ISSUE_CLOSED unless a person acting without a session resolves a question " +
		"opened by its verified Legion daemon. A block ask's block records the new state too. " +
		"Only the asking session or a credential holding the person scope can close an approval request (otherwise 403 NOT_AUTHOR). " +
		"On an open issue, any caller can close a question, a bearer naming its session in actor. " +
		"A token the secrets broker minted for a person's pod holds the person scope but is not the person. " +
		"Its close of an approval request another session asked for is 403 PERSON_POD_TOKEN. " +
		"A person who will not answer declines instead, on POST /api/v1/asks/{id}/decline." +
		" Supply kind and a nonempty reason to retract or resolve an open ask. For a block ask, the write " +
		"updates the stored block state without applying the document growth limits. An oversized document " +
		"does not prevent resolution. A reason that starts with removed from the document in version returns " +
		"400 INVALID_RESOLUTION. The prefix identifies a retraction that settlement can undo when the block " +
		"returns. Only retracted and resolved are accepted. Other kinds return 400 INVALID_RESOLUTION. Issue " +
		"closure writes withdrawn. POST /api/v1/asks/{id}/decline writes declined. The approval-author " +
		"check runs inside the close's transaction after its state checks: an ask already closed returns " +
		"409 ASK_RESOLVED to every caller. A refused close leaves the approval request open in the person's " +
		"Inbox. The successor PUT /api/v2/asks/{id}/state accepts resolved or retracted and holds an approval " +
		"request to the same author rule (403 NOT_AUTHOR).",
	Handler:    (*server).resolveAsk,
	Successor:  successorIs(http.MethodPut, "/asks/{id}/state"),
	WriteClass: scopeProject,
	ID:         &idRoute{Kind: "ask", NotFound: apicode.NotFound},
	Shape:      routeShape{Status: http.StatusOK, Response: shapedAsk{}, Request: resolveAskInput{}},
})
