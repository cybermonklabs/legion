package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/references/questions",
	Caller:      callerRule{Kind: callerSignedIn},
	Description: "The question map of one reference source's document: ?kind= one of artifact, ask, comment or message and ?id= that source's whole uuid or a unique prefix of 8 characters or more. Answers {document, questions}: document the uuid of the document the source's text belongs to - its own for a document version, the document an ask or a comment is written on or anchored to, its issue's spec for an issue message - and questions each `:::ask{#id}` block that document's latest version declares, by block id, with the whole id of the ask settlement made for it and that ask's `dispatch://` address, which is what a `#id` in the source's text names and the address its edge is stored under (empty for an ask on an agent conversation's document, which no address names). A block no ask is settled for yet is absent, and a document declaring none answers []. The map of an ask, a comment or a message carries Cache-Control: private, max-age=60 and Vary: Cookie, so a browser answers a repeat within the minute from its own cache, and only under the sign-in that read it; the map of a document (kind=artifact), which an event refreshes, and every refusal carry no cache header. A source whose text belongs to no document - a direct message, an id nothing holds - is 404 NOT_FOUND; a kind that is none of the four is 400 INVALID_KIND; a missing id is 400 INVALID_QUERY; an id prefix two sources carry is 409 ID_AMBIGUOUS.",
	Handler:     (*server).getReferenceQuestions,
	Successor:   deletedFor(http.MethodGet, "/asks?source={kind}:{id}"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:       routeShape{Status: http.StatusOK, Response: referenceQuestions{}, Params: referenceQuestionsQuery{}},
})
