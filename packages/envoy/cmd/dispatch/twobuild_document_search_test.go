//go:build twobuild

// The document search chunks' roll (migration 20261221070000) on the database both builds share
// (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Before the cutover a version insert writes document_search as the release before wrote it, so
// the previous build, which reads document_search alone, and this tree, which reads a document from
// its complete chunk state where that state is at its document_search row's version, name a
// document either build saved alike. A process of a build before this one registers no row of
// server_process_search_chunks, so while it serves the cutover is not set, the fill done or not
// (processes.EarlierSearchChunks); once it stops, this tree's passes set it, and a
// version insert after it writes the document's owed row and no document_search row, and this
// tree names the document once its build swaps. In CI's same-build job the previous build is this
// tree, which registers: there the cutover is set while both serve.
func TestTheDocumentSearchCutoverWaitsForThePreviousBuildAndBothBuildsNameADocumentAlikeBeforeIt(t *testing.T) {
	builds := newTwoBuilds(t)
	ctx := context.Background()
	database := builds.database
	// The lane database's later boot served with no process of the previous build beside it, so its
	// passes may have set the cutover; a rollout's first process of this tree boots beside the
	// previous build's. document-search-rebuild takes the database back to a document_search every
	// save writes, and clearing its refusal, as a release does, leaves the cutover to the processes
	// started here.
	testwait.Until(t, "the rebuild of the lane database's document_search", func() (store.DocumentSearchRebuildStep, bool) {
		got, err := database.StepDocumentSearchRebuild(ctx)
		if err != nil && !errors.Is(err, store.ErrSearchChunksBusy) {
			t.Fatalf("rebuild the lane database's document_search: %v", err)
		}
		return got, got.Done
	})
	if _, err := database.Pool.Exec(ctx, `update search_chunk_cutover set cut_refused_at = null where family = 'document'`); err != nil {
		t.Fatalf("clear the rebuild's refusal: %v", err)
	}
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	state := func() (filled, cut bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select filled_at is not null, cut_at is not null from search_chunk_cutover where family = 'document'`).Scan(&filled, &cut); err != nil {
			t.Fatalf("read the document search cutover: %v", err)
		}
		return filled, cut
	}
	earlier, err := processes.EarlierSearchChunks(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read whether an earlier build serves: %v", err)
	}
	t.Logf("the %s registers no document search row (an earlier build in the fleet): %t", builds.previousName(), earlier)
	if _, cut := state(); earlier && cut {
		t.Fatalf("the cutover is set while the %s, which reads document_search alone, serves", builds.previousName())
	}

	project := uniqueProjectKey(t, "DSCH")
	previous.createProject(t, project, "Document search roll")
	// documents answers the documents the keyword search of p for word in the project finds, in id
	// order, and whether it answered at all. The documents are issue specs, which this tree's related
	// check names by their issues (a spec's words find its issue, and an owner keeps its issue row
	// over its document), so the builds are compared by their search of documents alone.
	documents := func(p *dispatchProcess, word string) ([]string, bool) {
		t.Helper()
		answer := p.send(t, http.MethodGet, "/api/v1/search?q="+word+"&keywords_only=true&kind=document&project="+project, "", asUser(dispatchTestLogin))
		if answer.status != http.StatusOK {
			return nil, false
		}
		var page struct{ Results []struct{ Kind, ID string } }
		if err := json.Unmarshal(answer.body, &page); err != nil {
			t.Fatalf("read the %s's search for %s: %v", builds.buildName(p), word, err)
		}
		ids := []string{}
		for _, item := range page.Results {
			if item.Kind == "document" {
				ids = append(ids, item.ID)
			}
		}
		slices.Sort(ids)
		return ids, true
	}
	names := func(p *dispatchProcess, word, document string) bool {
		t.Helper()
		ids, _ := documents(p, word)
		return slices.Contains(ids, document)
	}
	_, older := previous.createIssueIn(t, project, "Tide tables", "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.")
	_, newer := current.createIssueIn(t, project, "Chart room", "The astrolabe hangs by the chart table.")
	for word, document := range map[string]string{"portolan": older, "astrolabe": newer} {
		var legacy int
		if err := database.Pool.QueryRow(ctx, `select count(*) from document_search where artifact_id = $1::uuid`, document).Scan(&legacy); err != nil || earlier && legacy != 1 {
			t.Fatalf("before the cutover the save of %s left %d document_search rows (%v); want its own", document, legacy, err)
		}
		testwait.Eventually(t, "the "+builds.previousName()+"'s search to find "+document+" by its word "+word, func() bool {
			return names(previous, word, document)
		})
		testwait.Eventually(t, "both builds' searches to find the same documents by "+word, func() bool {
			was, answered := documents(previous, word)
			is, answeredToo := documents(current, word)
			return answered && answeredToo && slices.Contains(is, document) && slices.Equal(was, is)
		})
	}

	if earlier {
		testwait.Eventually(t, "the fill of the document search states", func() bool { filled, _ := state(); return filled })
		testwait.Span(t, 3*time.Second, "a step of this tree's passes runs at once after the fill's last batch and finds the earlier build serving; nothing of the passes shows that step")
		if _, cut := state(); cut {
			t.Fatalf("the cutover was set while the %s serves", builds.previousName())
		}
	} else {
		testwait.Until(t, "the cutover beside a previous build that registers", func() (bool, bool) { _, cut := state(); return cut, cut })
	}

	stop(t, previous)
	// A step of the passes that found the previous build serving runs again after a minute
	// (issueSpecSearchWaitRetry), so the cutover may follow its stop by more than Eventually's minute.
	testwait.Until(t, "the cutover once the "+builds.previousName()+" stopped", func() (bool, bool) { _, cut := state(); return cut, cut })
	_, later := current.createIssueIn(t, project, "Lamp room", "The quadrant rests on the lamp room sill.")
	var legacy int
	if err := database.Pool.QueryRow(ctx, `select count(*) from document_search where artifact_id = $1::uuid`, later).Scan(&legacy); err != nil || legacy != 0 {
		t.Fatalf("after the cutover the save of %s left %d document_search rows (%v); want its owed row alone", later, legacy, err)
	}
	testwait.Eventually(t, "this tree's search to find "+later+" once its build swaps", func() bool {
		return names(current, "quadrant", later)
	})
}
