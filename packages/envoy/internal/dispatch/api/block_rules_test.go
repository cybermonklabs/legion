package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// R4's rule of document_blocks and block_refs: the tables hold the blocks and the links of a
// document's latest version and nothing of the versions before it. A version of notes.md drops a
// list nested in a list item, whose paragraph holds a link, and a link of a paragraph it keeps;
// document_blocks then holds exactly the blocks GET …/blocks lists for the version, none of the
// dropped ones, and block_refs exactly the version's one link. The blocks route, GET
// /api/v1/block-links and GET /api/v2/references answer the same, byte for byte, from a server
// with no room open on the database storetest.Restore made of it, which holds the same rows.
func TestAVersionThatDropsABlockAndALinkDeletesTheirRows(t *testing.T) {
	t.Parallel()
	cases := storetest.RuleCases(t, "document_blocks", "block_refs")
	handler, database := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "RULE")
	holdIt := ":::callout{#hold-it kind=\"note\" title=\"\"}\nHold it.\n:::"
	issue := createSpecIssue(t, handler, "RULE", shipIt("Ship it.")+"\n\n"+holdIt+"\n\nOther paragraph.\n")
	specRef := "dispatch://" + issue.Key + "/spec"
	shipRef, holdRef := specRef+"#b-ship%5Fit", specRef+"#b-hold-it"
	shipTarget, holdTarget := issue.Key+"/spec#ship_it", issue.Key+"/spec#hold-it"

	both := "Ship per " + shipRef + " and hold per " + holdRef + "."
	inner := "Inner item that holds per " + holdRef + "."
	notes := uploadIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\n"+both+"\n\n- Outer item.\n  - "+inner+"\n- Another outer item.\n")
	notesRef := "dispatch://" + issue.Key + "/artifact/" + notes.Slug
	first := blockIDsByText(t, handler, notes.ID)
	bothID, innerID := first[both], first[inner]
	if bothID == "" || innerID == "" {
		t.Fatalf("the first version's paragraphs %q and %q are not among GET …/blocks: %v", both, inner, first)
	}
	firstBlocks := listedBlockIDs(t, handler, notes.ID)
	requireBlockRefs(t, database, notes.ID, "the first version", []ruleLink{
		{bothID, "mentions", "block", holdTarget},
		{bothID, "mentions", "block", shipTarget},
		{innerID, "mentions", "block", holdTarget},
	})

	kept := "Ship per " + shipRef + "."
	uploadIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\n"+kept+"\n\n- Outer item.\n- Another outer item.\n")
	keptID := blockIDsByText(t, handler, notes.ID)[kept]
	if keptID == "" {
		t.Fatalf("the second version's paragraph %q is not among GET …/blocks", kept)
	}
	versionBlocks := listedBlockIDs(t, handler, notes.ID)
	var dropped []string
	for _, id := range firstBlocks {
		if !slices.Contains(versionBlocks, id) {
			dropped = append(dropped, id)
		}
	}
	if !slices.Contains(dropped, innerID) {
		t.Fatalf("the second version keeps the nested paragraph %s, want it dropped: its blocks are %v", innerID, versionBlocks)
	}
	stored := documentBlockIDs(t, database, notes.ID)
	for _, id := range dropped {
		if slices.Contains(stored, id) {
			t.Errorf("document_blocks still holds block %s, which the latest version dropped", id)
		}
	}
	if !slices.Equal(stored, versionBlocks) {
		t.Fatalf("document_blocks holds the blocks %v of notes.md, want exactly the latest version's %v", stored, versionBlocks)
	}
	cases.Pass("document_blocks", storetest.CaseRule)
	links := []ruleLink{{keptID, "mentions", "block", shipTarget}}
	requireBlockRefs(t, database, notes.ID, "the latest version", links)
	cases.Pass("block_refs", storetest.CaseRule)

	logTableSizes(t, database, "block-rules", []tableSizeItem{
		{"document_blocks", storetest.ItemRow}, {"document_blocks", storetest.ItemBlock},
		{"block_refs", storetest.ItemRow}, {"block_refs", storetest.ItemLink},
	})

	reads := []string{
		"/api/v1/artifacts/" + notes.ID + "/blocks",
		"/api/v1/block-links?" + url.Values{"from": {notesRef}, "to": {specRef}}.Encode(),
		"/api/v2/references?" + url.Values{"to": {shipRef}}.Encode(),
		"/api/v2/references?" + url.Values{"to": {holdRef}}.Encode(),
	}
	answers := make([]string, len(reads))
	for index, target := range reads {
		answers[index] = ruleAnswer(t, handler, target)
	}

	restored := storetest.Restore(t, database)
	restoredHandler, _, _ := newTestServer(t, testServerOptions{store: restored, settle: time.Hour})
	if got := documentBlockIDs(t, restored, notes.ID); !slices.Equal(got, stored) {
		t.Fatalf("the restore's document_blocks holds %v of notes.md, want %v", got, stored)
	}
	requireBlockRefs(t, restored, notes.ID, "the restore", links)
	for index, target := range reads {
		if got := ruleAnswer(t, restoredHandler, target); got != answers[index] {
			t.Fatalf("GET %s answers otherwise from the restore:\n%s\nwant\n%s", target, got, answers[index])
		}
	}
	cases.Pass("document_blocks", storetest.CaseRestore)
	cases.Pass("block_refs", storetest.CaseRestore)
}

// listedBlockIDs is the id of each block GET …/blocks lists for the document, sorted.
func listedBlockIDs(t *testing.T, handler http.Handler, artifactID string) []string {
	t.Helper()
	var ids []string
	for _, block := range decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice")) {
		ids = append(ids, block.ID)
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

// documentBlockIDs is the block id of each document_blocks row of the document, sorted.
func documentBlockIDs(t *testing.T, database *store.Store, artifactID string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select block_id from document_blocks where artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the document_blocks rows of %s: %v", artifactID, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the document_blocks rows of %s: %v", artifactID, err)
	}
	slices.Sort(ids)
	return ids
}

// ruleLink is a block_refs row as the rule reads it: the block that holds the link, the link's
// kind and its target's kind and id.
type ruleLink [4]string

// requireBlockRefs fails unless the document's block_refs rows (readBlockRefs) are exactly want.
func requireBlockRefs(t *testing.T, database *store.Store, artifactID, stage string, want []ruleLink) {
	t.Helper()
	var got []ruleLink
	for _, row := range readBlockRefs(t, database, artifactID) {
		got = append(got, ruleLink{row.BlockID, row.Kind, row.ToKind, row.ToID})
	}
	byKey := func(a, b ruleLink) int { return slices.Compare(a[:], b[:]) }
	slices.SortFunc(got, byKey)
	want = slices.SortedFunc(slices.Values(want), byKey)
	if !slices.Equal(got, want) {
		t.Fatalf("%s: block_refs holds %q of %s, want exactly %q", stage, got, artifactID, want)
	}
}

// ruleAnswer is GET target as alice, its body as answered; any status but 200 fails the test.
func ruleAnswer(t *testing.T, handler http.Handler, target string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return response.Body.String()
}

// tableSizeItem is a table and the item a table-size: line divides its bytes by.
type tableSizeItem struct{ table, item string }

// logTableSizes logs the table-size: line of each table and item on database, for a rule test
// whose one document is no fixture of IssueTableItems: its items are the table's rows, and for a
// document the documents it holds rows of.
func logTableSizes(t *testing.T, database *store.Store, fixture string, sizes []tableSizeItem) {
	t.Helper()
	for _, size := range sizes {
		rows, bytes := storetest.MeasureTable(t, database, size.table)
		items := rows
		if size.item == storetest.ItemDocument {
			if err := database.Pool.QueryRow(context.Background(), `select count(distinct artifact_id) from `+size.table).Scan(&items); err != nil {
				t.Fatalf("count the documents of %s: %v", size.table, err)
			}
		}
		storetest.LogTableSize(t, fixture, size.table, size.item, rows, items, bytes)
	}
}
