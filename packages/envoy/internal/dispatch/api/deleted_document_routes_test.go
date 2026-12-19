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
	// answerDelete is the delete itself, which answers a document a database holds marked 204 and
	// changes nothing (removeArtifact).
	answerDelete
	// answerRestore is the restore, which this Dispatch refuses 409 RESTORE_NOT_AVAILABLE.
	answerRestore
)

// deletedDocumentAnswers is the answer of every route that reaches a document a delete can mark,
// by "<method> <pattern>": each route of /api/v1 and /api/v2 whose pattern names a document by its
// id or its slug (keyedByADocument), and each of documentReachingRoutes.
// TestEveryRouteKeyedByADocumentHasItsDeletedAnswer holds it to the mounted table, so a route
// added under /artifacts/{id} or /artifacts/{slug} fails that test until it is classed here,
// and an entry whose route goes fails it until it is taken out.
var deletedDocumentAnswers = map[string]deletedDocumentAnswer{}

// AddDeletedDocumentAnswers adds entries to deletedDocumentAnswers, each from the module file of its route (addToMap).
func AddDeletedDocumentAnswers(entries map[string]deletedDocumentAnswer) struct{} {
	return addToMap("deletedDocumentAnswers", deletedDocumentAnswers, entries, servedAsKeyed)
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
// GET /ws/doc/{room}, which server.go mounts beside the table rather than in it, is left out, and
// so are the duplicate reads, which are the near-copy gate an issue create runs (duplicateGate)
// and no route of their own.
var documentReachingRoutes = []string{}

// AddDocumentReachingRoutes adds entries to documentReachingRoutes, each from the module file of its route (addToSlice).
func AddDocumentReachingRoutes(entries []string) struct{} {
	return addToSlice("documentReachingRoutes", &documentReachingRoutes, entries, keyedAsItself, servedAsKeyed)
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

// everyRouteKeyedByADocumentHasItsDeletedAnswer is
// TestEveryRouteKeyedByADocumentHasItsDeletedAnswer's walk of routes, the composed routes: it walks
// every route /api/v1 and /api/v2 mount, every module's, read from the composed routes alone with
// no database, and holds deletedDocumentAnswers to it
// (deletedAnswerFaults): each route that names a document by its id or its slug, and each route
// of documentReachingRoutes, has one answer for a deleted document, and each entry names a route
// the walk takes. Its controls add a made-up route under /artifacts/{id} to the walk, and an
// entry for it to the answers, and each is refused by name.
func everyRouteKeyedByADocumentHasItsDeletedAnswer(t *testing.T, routes []apiRoute) {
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
