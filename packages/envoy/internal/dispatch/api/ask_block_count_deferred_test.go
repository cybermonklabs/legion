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
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deferredCitationBound = 8

const deferredCitingParagraphs = "\nThe first paragraph that cites it: #q1.\n\nThe second paragraph that cites it: #q1.\n"

const deferredDecisionCitations = "\nThe paragraph that cites it: #q1.\n\n:::decision{#d1}\nThe decision's own paragraph cites it as well: #q1.\n:::\n"

func deferredCitationDocument(citing string) string {
	var markdown strings.Builder
	markdown.WriteString("# A long document\n\n:::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich way does the rollout go?\n\n- Wide\n- Narrow\n:::\n")
	markdown.WriteString(citing)
	for line := 1; line <= 3*deferredCitationBound; line++ {
		fmt.Fprintf(&markdown, "\nLine %d of the rest of the document.\n", line)
	}
	return markdown.String()
}

type deferredCitation struct {
	handler         http.Handler
	database        *store.Store
	documentService *docs.Service
	issueKey        string
	document        string
	ask             string
}

func settleDeferredCitation(t *testing.T, markdown string) deferredCitation {
	t.Helper()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Identity: headerIdentity(database), Settle: 20 * time.Millisecond,
			DeferBlockIndexBlocks: deferredCitationBound,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "A long document", markdown)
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
	return deferredCitation{handler: handler, database: database, documentService: documentService, issueKey: issue.Key, document: issue.PrimaryArtifactID, ask: ask}
}

// A document of more blocks than a write indexes in its own transaction leaves its blocks to the
// block-index reconciliation, and its settlement opens a question two of its paragraphs cite by
// `#id`. The read of the document's asks once the ask is listed counts both citations, one for
// each paragraph, as the read after the block index drained the document does, both before and
// after the kept counts' worker first stores the ask's count.
func TestALongDocumentsAsksReadCountsEachParagraphCitingAQuestionOnceItOpens(t *testing.T) {
	t.Parallel()
	rig := settleDeferredCitation(t, deferredCitationDocument(deferredCitingParagraphs))
	handler, database, documentService, ask := rig.handler, rig.database, rig.documentService, rig.ask
	asks := []string{ask}
	target := "/api/v1/issues/" + rig.issueKey + "/asks?state=all&document=" + rig.document + "&include_issue_open=1"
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

	opened, openedLive, openedCitations := read(), live(), askBlockCitations(t, database, rig.document, asks)
	askCountFill(t, database)
	stored, storedCitations := read(), askBlockCitations(t, database, rig.document, asks)
	drainBlockIndexes(t, database, documentService)
	askCountFill(t, database)
	settled, settledCitations := read(), askBlockCitations(t, database, rig.document, asks)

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

// The paragraphs a long document's settlement indexes because they cite a question it opened,
// deleted by a later version before the block-index reconciliation indexes the document, leave no
// live node once the reconciliation has drained it: its pass over the later version finds each
// paragraph's document_blocks row, which the settlement wrote with the node, deletes the row and
// states the node gone.
func TestALongDocumentsCitingParagraphsDeletedBeforeTheDrainLeaveNoLiveNode(t *testing.T) {
	t.Parallel()
	rig := settleDeferredCitation(t, deferredCitationDocument(deferredCitingParagraphs))
	ctx := context.Background()
	var refKey string
	if err := rig.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, rig.document).Scan(&refKey); err != nil {
		t.Fatalf("read the document's ref key: %v", err)
	}
	rows, err := rig.database.Pool.Query(ctx, `
		select block_id from block_refs where artifact_id = $1 and to_kind = 'ask' and to_id = $2 order by block_id`, rig.document, rig.ask)
	if err != nil {
		t.Fatalf("read the blocks citing the ask: %v", err)
	}
	var nodes []string
	for rows.Next() {
		var block string
		if err := rows.Scan(&block); err != nil {
			t.Fatalf("scan a block citing the ask: %v", err)
		}
		nodes = append(nodes, refKey+"#"+block)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks citing the ask: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("the settlement indexed %d blocks citing the ask (%v), want the two citing paragraphs", len(nodes), nodes)
	}
	state := func(node string) string {
		t.Helper()
		var state string
		if err := rig.database.Pool.QueryRow(ctx, `
			select coalesce((select state from graph_nodes where kind = $1 and id = $2), 'no node')`, refs.BlockNodeKind, node).Scan(&state); err != nil {
			t.Fatalf("read the state of node %s: %v", node, err)
		}
		return state
	}
	for _, node := range nodes {
		if held := state(node); held != graphstore.StateLive {
			t.Fatalf("the settlement leaves the citing paragraph's node %s %s, want live", node, held)
		}
	}

	if _, err := replaceDocumentText(rig.database, rig.documentService, rig.document, deferredCitationDocument(""), model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("write a version without the citing paragraphs: %v", err)
	}
	drainBlockIndexes(t, rig.database, rig.documentService)

	for _, node := range nodes {
		if held := state(node); held == graphstore.StateLive {
			t.Errorf("the citing paragraph's node %s is live after the reconciliation indexed the version that deleted it, want gone", node)
		}
	}
}

func TestALongDocumentsAsksReadCountsAParagraphCitingAQuestionInsideADecisionOnceItOpens(t *testing.T) {
	t.Parallel()
	rig := settleDeferredCitation(t, deferredCitationDocument(deferredDecisionCitations))
	ctx := context.Background()
	asks := []string{rig.ask}
	target := "/api/v1/issues/" + rig.issueKey + "/asks?state=all&document=" + rig.document + "&include_issue_open=1"
	read := func() []int {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return listedCounts(t, response.Body.Bytes(), asks)[rig.ask]
	}
	unrowed := func() []string {
		t.Helper()
		rows, err := rig.database.Pool.Query(ctx, `
			select n.id from graph_nodes n
			join artifacts a on a.ref_key = split_part(n.id, '#', 1)
			where a.id = $1 and n.kind = $2 and n.state <> $3
			  and not exists (select 1 from document_blocks d where d.artifact_id = a.id and d.node_id = n.id)
			order by n.id`, rig.document, refs.BlockNodeKind, graphstore.StateGone)
		if err != nil {
			t.Fatalf("read the document's live block nodes with no row: %v", err)
		}
		defer rows.Close()
		var nodes []string
		for rows.Next() {
			var node string
			if err := rows.Scan(&node); err != nil {
				t.Fatalf("scan a live block node with no row: %v", err)
			}
			nodes = append(nodes, node)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the document's live block nodes with no row: %v", err)
		}
		return nodes
	}

	opened, openedCitations, openedUnrowed := read(), askBlockCitations(t, rig.database, rig.document, asks), unrowed()
	askCountFill(t, rig.database)
	stored := read()
	drainBlockIndexes(t, rig.database, rig.documentService)
	askCountFill(t, rig.database)
	settled, settledCitations := read(), askBlockCitations(t, rig.database, rig.document, asks)

	if len(settled) != 1 || settled[0] != 2 {
		t.Fatalf("after the block index drained and the worker counted, the read counts the ask %v, want [2]: the paragraph and the decision's paragraph cite it\n\t%s",
			settled, settledCitations)
	}
	if len(opened) != 1 || opened[0] != 2 {
		t.Errorf("once the ask opened, the read counts it %v, and [2] once the block index drained: the paragraph and the decision's paragraph cite it\n\t%s",
			opened, openedCitations)
	}
	if len(stored) != 1 || stored[0] != 2 {
		t.Errorf("once the worker first counted the ask, the read counts it %v, and [2] once the block index drained", stored)
	}
	if len(openedUnrowed) != 0 {
		t.Errorf("once the ask opened, the document's live block nodes %v have no document_blocks row, want every live block node with its row", openedUnrowed)
	}
}
