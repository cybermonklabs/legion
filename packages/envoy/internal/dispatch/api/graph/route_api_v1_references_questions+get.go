package graph

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"net/http"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/references/questions",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightOpenOnly,
	Description: "The question map of one reference source's document: ?kind= one of artifact, ask, comment or message and ?id= that source's whole uuid or a unique prefix of 8 characters or more. Answers {document, questions}: document the uuid of the document the source's text belongs to - its own for a document version, the document an ask or a comment is written on or anchored to, its issue's spec for an issue message - and questions each `:::ask{#id}` block that document's latest version declares, by block id, with the whole id of the ask settlement made for it and that ask's `dispatch://` address, which is what a `#id` in the source's text names and the address its edge is stored under (empty for an ask on an agent conversation's document, which no address names). A block no ask is settled for yet is absent, and a document declaring none answers []. " +
		"A 200 read by a whole id carries a sealed ETag, `\"" + core.QuestionMapETagPrefix + "<base64url>\"`: an AES-256-GCM seal, under a key derived from DISPATCH_SIGNING_KEY, of the revision of each key the map is made of, which the database's triggers move at every write of it (migration 20261203165018_question_map_revisions and the nine trigger migrations after it, 20261203165019 to 20261203165027). " +
		"No ETag goes on a map that holds a copy whose source only its opening line names, on a read that meets a row in a shape no route writes (a copy whose source ask is on no document or missing, or a scope walk reading a comment or ask of another owner), on a read of kind=artifact by a whole id of a document that is not stored, that the reader may not see or that belongs to no project (a file of an agent's conversation), which answers [] as a document declaring none does, on a read by an id prefix, or on a refusal. " +
		"Sending If-None-Match answers 304 Not Modified with the tag and no body, from one statement over the revision tables, only when it holds the tag of the caller's last answer, alone or in a comma-separated list of at most " +
		core.RouteDescriptionNumbers.Sprintf("%d", questionMapETagMaxList) +
		" entity tags compared weakly (RFC 9110 §13.1.2, with `*` read as no field), while no write of the map's document, of a document its copies are read from, of the owner's reply chains, primary spec, copies, removals or node visibility, or of the project's access has been made. A longer list reads the map, which answers 200 with a fresh tag. So does a map that holds copies while any project is private, and always for a limited member. " +
		"A tag opens only for the reader, the source, the build and the " + texttrees.Header + " variant it was sealed for. Two reads of one state give two tags. " +
		"All maps, including kind=artifact, carry Cache-Control: private, no-cache on 200 and 304 so each use revalidates the request's caller. All answers vary on Authorization, Cookie, X-Dispatch-User and X-Goog-IAP-JWT-Assertion, beside their other Vary fields. Caller-bearing refusals carry private, no-store unless they already prohibit storage. " +
		"GET /api/v2/asks?source=<kind>:<id>, its /api/v2 successor, reads the same map and answers no ETag and no 304. " +
		"A source whose text belongs to no document - a direct message, an id nothing holds (an ask, comment or message id, or a kind=artifact id prefix; a whole kind=artifact id nothing holds answers [], as above) - and an ask, comment or message source whose document the reader may not see are 404 NOT_FOUND; a kind that is none of the four is 400 INVALID_KIND; a missing id is 400 INVALID_QUERY; an id prefix two sources carry is 409 ID_AMBIGUOUS.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getReferenceQuestions(arg0, arg1)
	},
	Successor:             core.DeletedFor(http.MethodGet, "/asks?source={kind}:{id}"),
	Read:                  routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:                 core.RouteShape{Status: http.StatusOK, Response: displaymodel.ReferenceQuestions{}, Params: referenceQuestionsQuery{}},
	ResolvesQueryIDPrefix: true,
})
