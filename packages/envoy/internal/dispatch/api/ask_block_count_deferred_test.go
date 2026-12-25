package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deferredCitationBound = 8

func deferredCitationDocument() string {
	var markdown strings.Builder
	markdown.WriteString("# A long document\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich way does the rollout go?\n\n- Wide\n- Narrow\n:::\n")
	markdown.WriteString("\nThe first paragraph that cites it: #q1.\n\nThe second paragraph that cites it: #q1.\n")
	for line := 1; line <= 3*deferredCitationBound; line++ {
		fmt.Fprintf(&markdown, "\nLine %d of the rest of the document.\n", line)
	}
	return markdown.String()
}

// A document of more blocks than a write indexes in its own transaction leaves its blocks to the
// block-index reconciliation, and its settlement opens a question two of its paragraphs cite by
// `#id`. The read of the document's asks once the ask is listed counts both citations, one for
// each paragraph, as the read after the block index drained the document does, both before and
// after the kept counts' worker first stores the ask's count.
func TestALongDocumentsAsksReadCountsEachParagraphCitingAQuestionOnceItOpens(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Identity: headerIdentity(database), Settle: 20 * time.Millisecond,
			DeferBlockIndexBlocks: deferredCitationBound,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "A long document", deferredCitationDocument())
	ask := testwait.Until(t, "the question block q1 to settle into an ask (the ask last listed)", func() (string, bool) {
		listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=all", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list the issue's asks: status=%d body=%s", listed.Code, listed.Body.String())
		}
		for _, opened := range decodeBody[[]model.Ask](t, listed) {
			if opened.BlockID != nil && *opened.BlockID == "q1" {
				return opened.ID, true
			}
		}
		return "", false
	})
	asks := []string{ask}
	target := "/api/v1/issues/" + issue.Key + "/asks?state=all&document=" + issue.PrimaryArtifactID + "&include_issue_open=1"
	read := func() []int {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return listedCounts(t, response.Body.Bytes(), asks)[ask]
	}
	live := func() int {
		t.Helper()
		counted, err := refs.BacklinkCounts(context.Background(), database.Pool, model.Actor{Kind: "user", ID: "alice"}, "ask", asks, refs.AskBacklinkExclusions)
		if err != nil {
			t.Fatalf("count the ask's backlinks: %v", err)
		}
		return counted[ask]
	}

	opened, openedLive, openedCitations := read(), live(), askBlockCitations(t, database, issue.PrimaryArtifactID, asks)
	askCountFill(t, database)
	stored, storedCitations := read(), askBlockCitations(t, database, issue.PrimaryArtifactID, asks)
	drainBlockIndexes(t, database, documentService)
	askCountFill(t, database)
	settled, settledCitations := read(), askBlockCitations(t, database, issue.PrimaryArtifactID, asks)

	if len(settled) != 1 || settled[0] != 2 {
		t.Fatalf("after the block index drained and the worker counted, the read counts the ask %v, want [2]: two paragraphs cite it\n\t%s",
			settled, settledCitations)
	}
	if len(opened) != 1 || opened[0] != 2 {
		t.Errorf("once the ask opened, the read counts it %v where the live statement counts %d, and [2] once the block index drained:\n\t%s",
			opened, openedLive, openedCitations)
	}
	if len(stored) != 1 || stored[0] != 2 {
		t.Errorf("once the worker first counted the ask, the read counts it %v, and [2] once the block index drained:\n\t%s",
			stored, storedCitations)
	}
}
