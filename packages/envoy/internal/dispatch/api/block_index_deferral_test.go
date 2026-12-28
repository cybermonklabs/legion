package api

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	itemsUnderTheBlockBound = 1_498
	blocksUnderTheBound     = itemsUnderTheBlockBound + 1
	itemsOverTheBlockBound  = 1_500
	blocksOverTheBound      = itemsOverTheBlockBound + 1
)

func deferralList(items int, target string) string {
	var body strings.Builder
	for item := 1; item < items; item++ {
		body.WriteString("- x\n")
	}
	body.WriteString("- Last " + target + "\n")
	return body.String()
}

func blockIndexVersion(t *testing.T, database *store.Store, artifactID string) *int {
	t.Helper()
	var version *int
	if err := database.Pool.QueryRow(context.Background(),
		`select version from document_block_versions where artifact_id = $1`, artifactID).Scan(&version); err != nil {
		t.Fatalf("read the block index version of %s: %v", artifactID, err)
	}
	return version
}

func mentionOf(t *testing.T, handler http.Handler, target string) model.GraphEdge {
	t.Helper()
	edges := graphEdges(t, handler, url.Values{"to": {target}, "kind": {"mentions"}}).Edges
	if len(edges) != 1 {
		t.Fatalf("mentions of %s = %#v, want exactly one", target, edges)
	}
	return edges[0]
}

func TestADocumentPastTheBlockBoundLeavesItsBlocksToTheReconciliation(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := context.Background()
	createReferenceAPIProject(t, handler, "CORE")
	mentioned := createReferenceAPIIssue(t, handler, "CORE")
	holder := createSpecIssue(t, handler, "CORE", "The heavy document's issue.\n")
	target := "dispatch://" + mentioned.Key
	item := "Last " + target

	notes := uploadDocument(t, handler, "/api/v1/issues/"+holder.Key, "heavy.md", deferralList(itemsOverTheBlockBound, target)).Artifact
	if indexed := blockIndexVersion(t, database, notes.ID); indexed != nil {
		t.Fatalf("the write indexed the blocks at version %d, want them left owed to the block-index reconciliation", *indexed)
	}
	if indexedBlocks, _ := readIndexedBlocks(t, database, notes.ID); len(indexedBlocks) != 0 {
		t.Fatalf("the write recorded %d block nodes, want none", len(indexedBlocks))
	}
	if edge := mentionOf(t, handler, target); edge.Node.Kind != "artifact" || edge.Node.ID != notes.ID {
		t.Fatalf("before the block-index reconciliation the mention of %s comes from %#v, want the document itself", target, edge.Node)
	}

	tick, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(ctx, docs.BlockIndexCursors{}, nil)
	if err != nil {
		t.Fatalf("one pass of the block-index reconciliation: %v", err)
	}
	if tick.Documents < 1 {
		t.Fatalf("the block-index reconciliation indexed %d documents (%+v), want the deferred one", tick.Documents, tick)
	}
	requireIndexedAt(t, database, notes.ID, 1)
	indexedBlocks, _ := readIndexedBlocks(t, database, notes.ID)
	if len(indexedBlocks) != blocksOverTheBound {
		t.Fatalf("the block-index reconciliation recorded %d block nodes of the %d-item list, want %d",
			len(indexedBlocks), itemsOverTheBlockBound, blocksOverTheBound)
	}
	holding := blockIDsByText(t, handler, notes.ID)[item]
	if holding == "" {
		t.Fatalf("no block of %s holds %q", notes.ID, item)
	}
	if edge := mentionOf(t, handler, target); edge.Node.Kind != "block" || edge.Node.BlockID != holding {
		t.Fatalf("after the block-index reconciliation the mention of %s comes from %#v, want block %q", target, edge.Node, holding)
	}
}

func TestADocumentUnderTheBlockBoundIsIndexedByItsOwnWrite(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "CORE")
	mentioned := createReferenceAPIIssue(t, handler, "CORE")
	holder := createSpecIssue(t, handler, "CORE", "The heavy document's issue.\n")
	target := "dispatch://" + mentioned.Key
	item := "Last " + target

	notes := uploadDocument(t, handler, "/api/v1/issues/"+holder.Key, "heavy.md", deferralList(itemsUnderTheBlockBound, target)).Artifact
	requireIndexedAt(t, database, notes.ID, 1)
	indexedBlocks, _ := readIndexedBlocks(t, database, notes.ID)
	if len(indexedBlocks) != blocksUnderTheBound {
		t.Fatalf("the write recorded %d block nodes of the %d-item list, want %d",
			len(indexedBlocks), itemsUnderTheBlockBound, blocksUnderTheBound)
	}
	holding := blockIDsByText(t, handler, notes.ID)[item]
	if holding == "" {
		t.Fatalf("no block of %s holds %q", notes.ID, item)
	}
	if edge := mentionOf(t, handler, target); edge.Node.Kind != "block" || edge.Node.BlockID != holding {
		t.Fatalf("the write's mention of %s comes from %#v, want block %q", target, edge.Node, holding)
	}
}

func TestASmallWriteKeepsTheFirstDeferredVersionForReconciliation(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	ctx := t.Context()
	createReferenceAPIProject(t, handler, "CORE")
	mentioned := createReferenceAPIIssue(t, handler, "CORE")
	holder := createSpecIssue(t, handler, "CORE", "The heavy document's issue.\n")
	path := "/api/v1/issues/" + holder.Key
	notes := uploadDocument(t, handler, path, "heavy.md",
		deferralList(itemsOverTheBlockBound, "dispatch://"+mentioned.Key)).Artifact
	if indexed := blockIndexVersion(t, database, notes.ID); indexed != nil {
		t.Fatalf("the first version indexed at %d, want it owed", *indexed)
	}
	uploadDocument(t, handler, path, "heavy.md", "The second version is short.\n")
	if indexed := blockIndexVersion(t, database, notes.ID); indexed != nil {
		t.Fatalf("the second write indexed at %d, want the two versions owed", *indexed)
	}
	reconcileBlockIndexPass(t, deps)
	var indexed []int
	if err := database.Pool.QueryRow(ctx,
		`select array_agg(version order by version) from document_indexed_versions where artifact_id = $1`,
		notes.ID).Scan(&indexed); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(indexed, []int{1, 2}) {
		t.Fatalf("the drain recorded block indexes for %v, want both versions 1 and 2", indexed)
	}
}

func TestAnIndexedParagraphPinReadsItsOwnIDInTheOwedVersion(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
	createReferenceAPIProject(t, handler, "CORE")
	mentioned := createReferenceAPIIssue(t, handler, "CORE")
	holder := createSpecIssue(t, handler, "CORE", "An issue holding an edited document.\n")
	path := "/api/v1/issues/" + holder.Key
	const words = "The retained paragraph."
	notes := uploadDocument(t, handler, path, "heavy.md", words+"\n").Artifact
	id := blockIDsByText(t, handler, notes.ID)[words]
	if id == "" {
		t.Fatal("version 1 did not retain the paragraph's ID")
	}
	uploadDocument(t, handler, path, "heavy.md", words+"\n\n"+
		deferralList(itemsOverTheBlockBound, "dispatch://"+mentioned.Key))
	if indexed := blockIndexVersion(t, database, notes.ID); indexed != nil {
		t.Fatalf("the second version indexed at %d, want the writer's listing still owed", *indexed)
	}
	address := refs.BlockRef("dispatch://"+holder.Key+"/artifact/heavy-md", id) + "@v1"
	node := decodeBody[struct {
		Node model.GraphNode `json:"node"`
	}](t, wantStatus(t, "read the retained paragraph through its indexed pin",
		referencesAt(t, handler, "to", address, "alice"), http.StatusOK)).Node
	if node.Pin == nil || node.Pin.State != "unchanged" || node.Text != words || node.BlockID != id || node.ChangedVersion != 1 {
		t.Fatalf("pinned paragraph = %+v, pin %+v; want ID %s and original text from version 1", node, node.Pin, id)
	}
}
