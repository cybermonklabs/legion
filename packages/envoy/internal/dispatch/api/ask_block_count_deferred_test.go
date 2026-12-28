package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/blocktexttest"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const deferredCitationBound = 8

const deferredCitingParagraphs = "\nThe first paragraph that cites it: #q1.\n\nThe second paragraph that cites it: #q1.\n"

const deferredCitationsOfTwoQuestions = "\n:::decision{#d1}\nThe decision's first paragraph cites the first question: #q1.\n\nIts second paragraph cites the next one: #q2.\n:::\n"

const deferredSecondQuestion = "\n:::ask{#q2 urgency=\"med\" multiple=\"false\"}\nWhich way does the second one go?\n\n- Up\n- Down\n:::\n"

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
	return deferredCitation{
		handler: handler, database: database, documentService: documentService,
		issueKey: issue.Key, document: issue.PrimaryArtifactID, ask: openedQuestion(t, handler, issue.Key, "q1"),
	}
}

func openedQuestion(t *testing.T, handler http.Handler, issueKey, block string) string {
	t.Helper()
	return testwait.Until(t, "the question block "+block+" to settle into an ask (the ask last listed)", func() (string, bool) {
		listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks?state=all", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list the issue's asks: status=%d body=%s", listed.Code, listed.Body.String())
		}
		for _, opened := range decodeBody[[]model.Ask](t, listed) {
			if opened.BlockID != nil && *opened.BlockID == block {
				return opened.ID, true
			}
		}
		return "", false
	})
}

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

func TestALongDocumentsBlockTextsReadTheSameFromTheSpansOnceItsQuestionOpens(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		again bool
	}{{"one question", false}, {"a second question before the drain", true}} {
		t.Run(c.name, func(t *testing.T) {
			// Not parallel: the case cap counts this test's time while its subtests run, so a parallel subtest would add its wait for a slot behind the package's other tests.
			markdown := deferredCitationDocument(deferredCitationsOfTwoQuestions)
			rig := settleDeferredCitation(t, markdown)
			requireTheTablesAgree := func(when string) {
				t.Helper()
				t.Log(when)
				refstest.RequireEveryOldTextHasItsSpan(t, rig.database.Pool)
				refstest.RequireEverySpanReadsAsTheOldTable(t, rig.database.Pool)
				refstest.RequireSpansConsistent(t, rig.database.Pool, blocktexttest.Hold)
			}
			requireTheTablesAgree("once the first question opened")
			if c.again {
				if _, err := replaceDocumentText(rig.database, rig.documentService, rig.document, markdown+deferredSecondQuestion, model.Actor{Kind: "user", ID: "alice"}); err != nil {
					t.Fatalf("write a version that adds the second question: %v", err)
				}
				openedQuestion(t, rig.handler, rig.issueKey, "q2")
				requireTheTablesAgree("once the second question opened")
			}
			drainBlockIndexes(t, rig.database, rig.documentService)
			requireTheTablesAgree("once the block index drained")

			before := blockTextRows(t, rig.database, refstest.BlockTextsTable)
			refstest.ApplyContract(t, rig.database.Pool)
			after := blockTextRows(t, rig.database, "document_block_history")
			without := func(rows, others []string) string {
				return strings.Join(slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return slices.Contains(others, row) }), "\n")
			}
			if !slices.Equal(after, before) {
				t.Errorf("after the contract migrations the block history lacks these rows of document_block_texts\n%s\nand holds these others\n%s", without(before, after), without(after, before))
			}
		})
	}
}

func blockTextRows(t *testing.T, database *store.Store, relation string) []string {
	t.Helper()
	var rows []string
	if err := database.Pool.QueryRow(context.Background(), `
		select array_agg(artifact_id || ' ' || block_id || '@v' || version || ': ' || coalesce(to_json(text)::text, 'no text') order by artifact_id, block_id, version)
		from `+relation).Scan(&rows); err != nil {
		t.Fatalf("read every row of %s: %v", relation, err)
	}
	if len(rows) == 0 {
		t.Fatalf("%s holds no row, so it compares nothing", relation)
	}
	return rows
}
