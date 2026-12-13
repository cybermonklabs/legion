package api

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// deletedDocumentAnswer is what one route answers for a deleted document of an issue or a
// project. Its zero value is no class, so an entry of deletedDocumentAnswers always names one of
// the five.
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
	// answerDelete is the delete itself: the first marks the document deleted, and a second
	// answers 204 and appends no event.
	answerDelete
	// answerRestore is the restore, which clears the mark and answers 200 with the document.
	answerRestore
)

// deletedDocumentAnswers is the answer of every route that reaches a document a delete can mark,
// by "<method> <pattern>": each route of /api/v1 and /api/v2 whose pattern names a document by its
// id or its slug (keyedByADocument), and each of documentReachingRoutes.
// TestEveryRouteKeyedByADocumentHasItsDeletedAnswer holds it to the mounted table, so a route
// added under /artifacts/{id} or /artifacts/{slug} fails that test until it is classed here,
// and an entry whose route goes fails it until it is taken out.
var deletedDocumentAnswers = map[string]deletedDocumentAnswer{
	// A document by its id, at /api/v1 and at /api/v2. The restore is one routeRow, served in both.
	"DELETE /api/v1/artifacts/{id}":                          answerDelete,
	"POST /api/v1/artifacts/{id}/restores":                   answerRestore,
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
	"DELETE /api/v2/artifacts/{id}":                          answerDelete,
	"POST /api/v2/artifacts/{id}/restores":                   answerRestore,
	"GET /api/v2/artifacts/{id}":                             answer410,
	"PATCH /api/v2/artifacts/{id}":                           answer410,
	"GET /api/v2/artifacts/{id}/asks":                        answerLive,
	"GET /api/v2/artifacts/{id}/comments":                    answerLive,
	"GET /api/v2/artifacts/{id}/events":                      answerLive,
	"GET /api/v2/artifacts/{id}/references":                  answerLive,
	"GET /api/v2/artifacts/{id}/reviews":                     answerLive,
	"POST /api/v2/artifacts/{id}/asks":                       answer410,
	"POST /api/v2/artifacts/{id}/comments":                   answer410,
	"POST /api/v2/artifacts/{id}/quoted-comments":            answer410,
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
	"POST /api/v2/issues/{key}/quoted-comments":             answer410,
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

// documentReachingRoutes is every route whose pattern names no document, by its id or its slug,
// though its answer reaches one: the lists and the uploads of an issue's and a project's
// documents, the issue reads that list them, a suggestion's settlement, the decision reads and a
// decision's state, a reader's mark of a document, the reference reads and a Define, an issue's
// comment, ask and check lists, the search and related reads, an ask's transitions, its reword
// and its Rewrite, an issue's comment and ask creates, whose anchor can name a document, the
// lens read, the writes of a lens, a finding and a risk, which can stand on one, and the writes of
// a node's state, its settle and a pointer out of it, which can be the document's own node or stand on it.
// The walk takes each of them as it takes a route keyedByADocument.
//
// GET /ws/doc/{room} and its follower's GET /ws/doc/{room}/follow, which server.go mounts beside
// the table rather than in it, are left out: a socket's admission answers a deleted document as
// not found (docs' serveDocumentSocket, issueOpen). So are the duplicate reads, which are the
// near-copy gate an issue create runs (duplicateGate) and no route of their own.
var documentReachingRoutes = []string{
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v2/issues/{key}/artifacts",
	"GET /api/v1/projects/{key}/artifacts",
	"GET /api/v2/projects/{key}/artifacts",
	"GET /api/v1/issues/{key}",
	"GET /api/v2/issues/{key}",
	"GET /api/v1/issues/{key}/summary",
	"POST /api/v1/issues/{key}/artifacts",
	"POST /api/v1/projects/{key}/artifacts",
	"POST /api/v2/issues/{key}/artifacts",
	"POST /api/v2/projects/{key}/artifacts",
	"POST /api/v1/comments/{id}/accept",
	"POST /api/v1/comments/{id}/reject",
	"PUT /api/v2/comments/{id}/state",
	"GET /api/v1/issues/{key}/decisions",
	"GET /api/v2/issues/{key}/decisions",
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
	"GET /api/v1/me/documents/{id}/read",
	"PUT /api/v1/me/documents/{id}/read",
	"GET /api/v2/me/marks/{kind}/{id}",
	"PATCH /api/v2/me/marks/{kind}/{id}",
	"GET /api/v2/me/marks",
	"PATCH /api/v2/me/marks",
	"GET /api/v1/references/questions",
	"POST /api/v1/definitions",
	"POST /api/v2/definitions",
	"GET /api/v1/references",
	"GET /api/v2/references",
	"GET /api/v1/issues/{key}/references",
	"GET /api/v2/issues/{key}/references",
	"GET /api/v1/block-links",
	"GET /api/v2/block-links",
	"GET /api/v1/reference-targets",
	"GET /api/v2/reference-targets",
	"GET /api/v2/nodes",
	"GET /api/v1/people/{login}/nodes",
	"GET /api/v1/issues/{key}/comments",
	"GET /api/v2/issues/{key}/comments",
	"GET /api/v1/issues/{key}/asks",
	"GET /api/v2/issues/{key}/asks",
	"GET /api/v1/issues/{key}/results",
	"GET /api/v2/issues/{key}/checks",
	"GET /api/v2/lenses",
	"GET /api/v1/search",
	"GET /api/v1/search/results",
	"GET /api/v2/search-results",
	"GET /api/v1/projects/{key}/related",
	"POST /api/v1/projects/{key}/related",
	"POST /api/v2/projects/{key}/related-searches",
	"POST /api/v1/asks/{id}/answer",
	"POST /api/v1/asks/{id}/decline",
	"POST /api/v1/asks/{id}/resolve",
	"PUT /api/v2/asks/{id}/state",
	"PATCH /api/v1/asks/{id}",
	"PATCH /api/v2/asks/{id}",
	"POST /api/v1/asks/{id}/rewrites",
	"POST /api/v2/asks/{id}/rewrites",
	"POST /api/v1/issues/{key}/comments",
	"POST /api/v2/issues/{key}/comments",
	"POST /api/v2/issues/{key}/quoted-comments",
	"POST /api/v1/issues/{key}/asks",
	"POST /api/v2/issues/{key}/asks",
	"POST /api/v1/issues/{key}/lenses",
	"POST /api/v2/issues/{key}/lenses",
	"POST /api/v1/issues/{key}/nodes/{id}/findings",
	"POST /api/v1/issues/{key}/risks",
	"POST /api/v1/issues/{key}/nodes/{id}/state",
	"POST /api/v1/issues/{key}/nodes/{id}/settle",
	"POST /api/v1/issues/{key}/nodes/{id}/pointers",
}

// keyedByADocument reports whether a route, written "<method> <pattern>", names a document by its
// id or its slug: its pattern holds /artifacts/{id} or /artifacts/{slug}, outside the routes of an
// agent's conversation, whose artifacts are never documents, and outside the test hooks, which
// the delete changes nothing of.
func keyedByADocument(route string) bool {
	_, pattern, _ := strings.Cut(route, " ")
	return (strings.Contains(pattern, "/artifacts/{id}") || strings.Contains(pattern, "/artifacts/{slug}")) &&
		!strings.Contains(pattern, "/agents/") && !strings.Contains(pattern, "/_test/")
}

// deletedAnswerFaults names, sorted, each way answers disagrees with mounted, the "<method>
// <pattern>" of each route /api/v1 and /api/v2 mount: a route the walk takes (a mounted one
// keyedByADocument, and each of documentReachingRoutes) that answers gives no class, a route of
// documentReachingRoutes that nothing mounts, an entry of answers that no mounted route has, an
// entry for a mounted route the walk does not take, and an entry whose class is none of the five.
// Each fault begins with the route it names.
func deletedAnswerFaults(mounted []string, answers map[string]deletedDocumentAnswer) []string {
	served := map[string]bool{}
	taken := map[string]bool{}
	for _, route := range mounted {
		served[route] = true
		if keyedByADocument(route) {
			taken[route] = true
		}
	}
	var faults []string
	for _, route := range documentReachingRoutes {
		taken[route] = true
		if !served[route] {
			faults = append(faults, fmt.Sprintf("%s is in documentReachingRoutes, and no route of /api/v1 or /api/v2 is mounted there", route))
		}
	}
	for route := range taken {
		if _, classed := answers[route]; !classed {
			faults = append(faults, fmt.Sprintf("%s reaches a document, and deletedDocumentAnswers gives it no answer: class it as the plan's route table does", route))
		}
	}
	for route, answer := range answers {
		switch {
		case !served[route]:
			faults = append(faults, fmt.Sprintf("%s is in deletedDocumentAnswers, and no route of /api/v1 or /api/v2 is mounted there", route))
		case !taken[route]:
			faults = append(faults, fmt.Sprintf("%s is in deletedDocumentAnswers, and the walk does not take it: its pattern names no document and documentReachingRoutes does not hold it", route))
		}
		if answer < answer410 || answer > answerRestore {
			faults = append(faults, fmt.Sprintf("%s has the answer %d in deletedDocumentAnswers, which is none of answer410, answerLive, answerListed, answerDelete and answerRestore", route, answer))
		}
	}
	slices.Sort(faults)
	return faults
}

// TestEveryRouteKeyedByADocumentHasItsDeletedAnswer walks every route /api/v1 and /api/v2 mount,
// read from the table alone with no database, and holds deletedDocumentAnswers to it
// (deletedAnswerFaults): each route that names a document by its id or its slug, and each route
// of documentReachingRoutes, has one answer for a deleted document, and each entry names a route
// the walk takes. Its controls add a made-up route under /artifacts/{id} to the walk, and an
// entry for it to the answers, and each is refused by name.
func TestEveryRouteKeyedByADocumentHasItsDeletedAnswer(t *testing.T) {
	t.Parallel()
	routes := (&server{}).routes()
	var mounted []string
	for _, route := range append(servedAt(apiV1, routes), servedAt(apiV2, routes)...) {
		mounted = append(mounted, route.Method+" "+route.Pattern)
	}
	faults := deletedAnswerFaults(mounted, deletedDocumentAnswers)
	for _, fault := range faults {
		t.Error(fault)
	}

	const widgets = "GET /api/v1/artifacts/{id}/widgets"
	// added is the faults beside the walk's own, so each control holds whatever the table holds.
	added := func(got []string) []string {
		return slices.DeleteFunc(got, func(fault string) bool { return slices.Contains(faults, fault) })
	}
	t.Run("control: a route keyed by a document that the answers do not class", func(t *testing.T) {
		got := added(deletedAnswerFaults(append(slices.Clone(mounted), widgets), deletedDocumentAnswers))
		if len(got) != 1 || !strings.HasPrefix(got[0], widgets+" reaches a document") {
			t.Fatalf("the walk with %s added faults %q beside its own, want one that names it unclassed", widgets, got)
		}
	})
	t.Run("control: an answer for a route that nothing mounts", func(t *testing.T) {
		answers := maps.Clone(deletedDocumentAnswers)
		answers[widgets] = answer410
		got := added(deletedAnswerFaults(mounted, answers))
		if len(got) != 1 || !strings.HasPrefix(got[0], widgets+" is in deletedDocumentAnswers, and no route") {
			t.Fatalf("the answers with %s added faults %q beside their own, want one that names it unmounted", widgets, got)
		}
	})
}
