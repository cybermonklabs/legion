package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/references/questions",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightFiltered,
	Description: "The question map of one reference source's document: ?kind= one of artifact, ask, comment or message and ?id= that source's whole uuid or a unique prefix of 8 characters or more. Answers {document, questions}: document the uuid of the document the source's text belongs to - its own for a document version, the document an ask or a comment is written on or anchored to, its issue's spec for an issue message - and questions each `:::ask{#id}` block that document's latest version declares, by block id, with the whole id of the ask settlement made for it and that ask's `dispatch://` address, which is what a `#id` in the source's text names and the address its edge is stored under (empty for an ask on an agent conversation's document, which no address names). A block no ask is settled for yet is absent, and a document declaring none answers []. " +
		"A tagged 200 read by a whole id carries a sealed ETag, `\"" + questionMapETagPrefix + "<base64url>\"`, when each declared block has its own visible ask, or when every block has an answer and the reader sees every project. Otherwise it carries the hash of the JSON body, and each poll reads the map before answering 304 only if that body is unchanged. The existing seal holds the revision of each key the map is made of, which the database's triggers move at every write of it (migration 20261203165018_question_map_revisions and the nine trigger migrations after it, 20261203165019 to 20261203165027). " +
		"No ETag goes on a map that holds a copy whose source only its opening line names, on a read that meets a row in a shape no route writes (a copy whose source ask is on no document or missing, or a scope walk reading a comment or ask of another owner), on a read of kind=artifact by a whole id of a document that is not stored or that the reader may not see, which answers [] as a document declaring none does, on a read by an id prefix, or on a refusal. " +
		"Sending a sealed If-None-Match answers 304 Not Modified with the tag and no body, from one statement over the revision tables, only when it holds the tag of the caller's last answer, alone or in a comma-separated list of at most " +
		routeDescriptionNumbers.Sprintf("%d", questionMapETagMaxList) +
		" entity tags compared weakly (RFC 9110 §13.1.2, with `*` read as no field), while no write of the map's document, of a document its copies are read from, of the owner's reply chains, primary spec, copies, removals or node visibility, or of the project's access has been made. A longer list reads the map, which answers 200 with a fresh tag. " +
		"A sealed tag opens only for the reader, the projects it sees, the source, the build and the " + displayTreesHeader + " variant it was sealed for. A reader whose view may hide projects accepts a sealed tag only when it records that each declared block had its own visible ask. Two seals of one state give two tags; equal outgoing bodies give the same body-hash tag. A body-hash tag is compared with the existing exact v1 If-None-Match rule after the map is read, never from a hidden source's revision. " +
		"The map of an ask, a comment or a message carries Cache-Control: private, max-age=60 and Vary: Cookie on both 200 and 304, so a browser answers a repeat within the minute from its own cache, and only under the sign-in that read it; the map of a document (kind=artifact), which an event refreshes, and every refusal carry no cache header. " +
		"GET /api/v2/asks?source=<kind>:<id>, its /api/v2 successor, reads the same map and answers no ETag and no 304. " +
		"A source whose text belongs to no document - a direct message, an id nothing holds (an ask, comment or message id, or a kind=artifact id prefix; a whole kind=artifact id nothing holds answers [], as above) - and an ask, comment or message source whose document the reader may not see are 404 NOT_FOUND; a kind that is none of the four is 400 INVALID_KIND; a missing id is 400 INVALID_QUERY; an id prefix two sources carry is 409 ID_AMBIGUOUS.",
	Handler:               (*server).getReferenceQuestions,
	Successor:             deletedFor(http.MethodGet, "/asks?source={kind}:{id}"),
	Read:                  readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:                 routeShape{Status: http.StatusOK, Response: referenceQuestions{}, Params: referenceQuestionsQuery{}},
	ResolvesQueryIDPrefix: true,
})
