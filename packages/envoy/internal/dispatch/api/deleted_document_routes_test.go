package api

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

type deletedDocumentAnswer int

const (
	answer410 deletedDocumentAnswer = iota + 1
	answerLive
	answerListed
	answerDelete
	answerRestore
)

var deletedDocumentAnswers = map[string]deletedDocumentAnswer{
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

	// (refuseDeletedDocumentParents); the state, the settle and a pointer out of the document's own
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

func keyedByADocument(route string) bool {
	_, pattern, _ := strings.Cut(route, " ")
	return (strings.Contains(pattern, "/artifacts/{id}") || strings.Contains(pattern, "/artifacts/{slug}")) &&
		!strings.Contains(pattern, "/agents/") && !strings.Contains(pattern, "/_test/")
}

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
