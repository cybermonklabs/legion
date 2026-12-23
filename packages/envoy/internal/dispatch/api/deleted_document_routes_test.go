package api

// deletedDocumentAnswer is what one route answers for a deleted document of an issue or a
// project. Its zero value is no class, so an entry of deletedDocumentAnswers always names one of
// the three.
type deletedDocumentAnswer int

const (
	// answer410 is 410 ARTIFACT_DELETED, whose body says who deleted the document and when.
	answer410 deletedDocumentAnswer = iota + 1
	// answerLive is the answer the route gives for a live document: the document's events,
	// comments, asks, reviews, check results and retained lenses, and a reference read whose node
	// of the document carries the deleted mark.
	answerLive
	// answerListed is a list, a read that lists the documents of an issue, or a search, which
	// leaves the deleted document out, and which lists it with its metadata and no text where a
	// list is asked include_deleted=true.
	answerListed
)

// deletedDocumentAnswers is the answer of every route that reaches a document a delete can mark,
// by "<method> <pattern>", which TestADeletedDocumentAnswersEachRouteOfTheTable drives.
var deletedDocumentAnswers = map[string]deletedDocumentAnswer{
	// A document by its id, at /api/v1 and at /api/v2.
	"GET /api/v1/artifacts/{id}":                             answer410,
	"PATCH /api/v1/artifacts/{id}":                           answer410,
	"POST /api/v1/artifacts/{id}/approval-requests":          answer410,
	"GET /api/v1/artifacts/{id}/asks":                        answerLive,
	"POST /api/v1/artifacts/{id}/asks":                       answer410,
	"GET /api/v1/artifacts/{id}/blocks":                      answer410,
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           answer410,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     answer410,
	"GET /api/v1/artifacts/{id}/changes":                     answer410,
	"GET /api/v1/artifacts/{id}/comments":                    answerLive,
	"POST /api/v1/artifacts/{id}/comments":                   answer410,
	"POST /api/v1/artifacts/{id}/edits":                      answer410,
	"GET /api/v1/artifacts/{id}/events":                      answerLive,
	"POST /api/v1/artifacts/{id}/plan-reviews":               answer410,
	"POST /api/v1/artifacts/{id}/rebuild":                    answer410,
	"GET /api/v1/artifacts/{id}/references":                  answerLive,
	"GET /api/v1/artifacts/{id}/reviews":                     answerLive,
	"POST /api/v1/artifacts/{id}/reviews":                    answer410,
	"GET /api/v1/artifacts/{id}/spec-form":                   answer410,
	"GET /api/v1/artifacts/{id}/subscribers":                 answer410,
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": answer410,
	"GET /api/v1/artifacts/{id}/text":                        answer410,
	"POST /api/v1/artifacts/{id}/versions":                   answer410,
	"GET /api/v1/artifacts/{id}/versions/{number}":           answer410,
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":  answer410,
	"GET /api/v2/artifacts/{id}":                             answer410,
	"PATCH /api/v2/artifacts/{id}":                           answer410,
	"GET /api/v2/artifacts/{id}/asks":                        answerLive,
	"GET /api/v2/artifacts/{id}/comments":                    answerLive,
	"GET /api/v2/artifacts/{id}/events":                      answerLive,
	"GET /api/v2/artifacts/{id}/references":                  answerLive,
	"GET /api/v2/artifacts/{id}/reviews":                     answerLive,
	"POST /api/v2/artifacts/{id}/asks":                       answer410,
	"POST /api/v2/artifacts/{id}/comments":                   answer410,
	"POST /api/v2/artifacts/{id}/reviews":                    answer410,
	"POST /api/v2/artifacts/{id}/edits":                      answer410,
	"POST /api/v2/artifacts/{id}/versions":                   answer410,
	"POST /api/v2/artifacts/{id}/approval-requests":          answer410,
	"POST /api/v2/artifacts/{id}/plan-reviews":               answer410,
	"POST /api/v2/artifacts/{id}/rebuilds":                   answer410,
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           answer410,
	"GET /api/v2/artifacts/{id}/changes":                     answer410,
	"GET /api/v2/artifacts/{id}/versions":                    answer410,
	"GET /api/v2/artifacts/{id}/versions/{number}":           answer410,
	"GET /api/v2/artifacts/{id}/subscribers":                 answer410,
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": answer410,

	// A document by its slug or its filename, which /api/v1 alone serves.
	"GET /api/v1/issues/{key}/artifacts/{slug}":                     answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":              answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":                answer410,
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}":   answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":              answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":  answer410,
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":           answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           answer410,
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": answer410,
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":            answer410,
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":         answer410,

	// The lists of an issue's and a project's documents, and the reads of an issue that list
	// them. An upload under the name or the slug of a deleted document is refused, since the
	// name stays held.
	"GET /api/v1/issues/{key}/artifacts":    answerListed,
	"GET /api/v2/issues/{key}/artifacts":    answerListed,
	"GET /api/v1/projects/{key}/artifacts":  answerListed,
	"GET /api/v2/projects/{key}/artifacts":  answerListed,
	"GET /api/v1/issues/{key}":              answerListed,
	"GET /api/v2/issues/{key}":              answerListed,
	"GET /api/v1/issues/{key}/summary":      answerListed,
	"POST /api/v1/issues/{key}/artifacts":   answer410,
	"POST /api/v1/projects/{key}/artifacts": answer410,
	"POST /api/v2/issues/{key}/artifacts":   answer410,
	"POST /api/v2/projects/{key}/artifacts": answer410,

	// The routes keyed by something else that reach a document. A suggestion's accept or reject
	// writes its document. A reader's mark of a document is the document's: PATCH /api/v2/me/marks
	// answers 410 for an entry that names a deleted one. GET /api/v1/references/questions reads the
	// text of the document's latest version, and a Define the text of the document it names or of
	// the one its ask is held in, anchored to or owned by (defineSubject).
	"POST /api/v1/comments/{id}/accept":                   answer410,
	"POST /api/v1/comments/{id}/reject":                   answer410,
	"PUT /api/v2/comments/{id}/state":                     answer410,
	"GET /api/v1/issues/{key}/decisions":                  answerListed,
	"GET /api/v2/issues/{key}/decisions":                  answerListed,
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": answer410,
	"GET /api/v1/me/documents/{id}/read":                  answer410,
	"PUT /api/v1/me/documents/{id}/read":                  answer410,
	"GET /api/v2/me/marks/{kind}/{id}":                    answer410,
	"PATCH /api/v2/me/marks/{kind}/{id}":                  answer410,
	"GET /api/v2/me/marks":                                answerListed,
	"PATCH /api/v2/me/marks":                              answer410,
	"GET /api/v1/references/questions":                    answer410,
	"POST /api/v1/definitions":                            answer410,
	"POST /api/v2/definitions":                            answer410,
	"GET /api/v1/references":                              answerLive,
	"GET /api/v2/references":                              answerLive,
	"GET /api/v1/issues/{key}/references":                 answerLive,
	"GET /api/v2/issues/{key}/references":                 answerLive,
	"GET /api/v1/block-links":                             answerLive,
	"GET /api/v2/block-links":                             answerLive,
	"GET /api/v1/reference-targets":                       answerLive,
	"GET /api/v2/reference-targets":                       answerLive,
	"GET /api/v2/nodes":                                   answerLive,
	"GET /api/v1/people/{login}/nodes":                    answerLive,
	"GET /api/v1/issues/{key}/comments":                   answerLive,
	"GET /api/v2/issues/{key}/comments":                   answerLive,
	"GET /api/v1/issues/{key}/asks":                       answerLive,
	"GET /api/v2/issues/{key}/asks":                       answerLive,
	"GET /api/v1/issues/{key}/results":                    answerLive,
	"GET /api/v2/issues/{key}/checks":                     answerLive,
	"GET /api/v2/lenses":                                  answerLive,
	"GET /api/v1/search":                                  answerListed,
	"GET /api/v1/search/results":                          answerListed,
	"GET /api/v2/search-results":                          answerListed,
	"GET /api/v1/projects/{key}/related":                  answerListed,
	"POST /api/v1/projects/{key}/related":                 answerListed,
	"POST /api/v2/projects/{key}/related-searches":        answerListed,

	// The writes that reach a document through what they name, which answer 410 where that
	// document is deleted. An ask's transition (an answer, a change of answer, a decline, a
	// resolution) writes the document that holds the ask's block (transitionAskTx), an ask's
	// reword rewrites that block (rewordAsk), and its Rewrite would (startAskRewrite). A comment
	// create or an ask create whose anchor names a document writes its mark into that document
	// (resolveAnchor). A lens invoked on a document, and a finding or a risk under a lens that
	// stands on one or on one of its blocks, is a node written under that document
	// (refuseDeletedDocumentParents); the state, the settle and a pointer out of the document's own
	// node, or of a node whose part_of walk ends at it, write on that document
	// (refuseDeletedStandingDocument).
	"POST /api/v1/asks/{id}/answer":                 answer410,
	"POST /api/v1/asks/{id}/decline":                answer410,
	"POST /api/v1/asks/{id}/resolve":                answer410,
	"PUT /api/v2/asks/{id}/state":                   answer410,
	"PATCH /api/v1/asks/{id}":                       answer410,
	"PATCH /api/v2/asks/{id}":                       answer410,
	"POST /api/v1/asks/{id}/rewrites":               answer410,
	"POST /api/v2/asks/{id}/rewrites":               answer410,
	"POST /api/v1/issues/{key}/comments":            answer410,
	"POST /api/v2/issues/{key}/comments":            answer410,
	"POST /api/v1/issues/{key}/asks":                answer410,
	"POST /api/v2/issues/{key}/asks":                answer410,
	"POST /api/v1/issues/{key}/lenses":              answer410,
	"POST /api/v2/issues/{key}/lenses":              answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/findings": answer410,
	"POST /api/v1/issues/{key}/risks":               answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/state":    answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/settle":   answer410,
	"POST /api/v1/issues/{key}/nodes/{id}/pointers": answer410,
}
