package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// The excerpt a page of the Referenced by list draws for a document's block leaves out the
// task-form comments that the whole text of the block the page shows proves a task's empty
// paragraph, read by that block's document and block id (pageExcerptBlockTexts), never the text of
// another document's block at the same address: a document whose block cites the issue, its id
// sorting first, moves away from the address it was indexed at, its text proving the cut's comment
// a task's empty paragraph, and a second document reuses that address for a block of a text of its
// own. Alice reads both, so the page shows the first document's block, the first of the two in the
// node read's order, and leaves out the comment its text proves, as the whole read does once the
// second document's block holds that address no more. The count is the rows the pages hold.
func TestReferencedByPagesDrawAnExcerptsCommentsFromTheBlockTheyShow(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{testHooks: true, settle: time.Hour})
	createReferenceAPIProject(t, handler, "ACME")
	issue := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "The issue a task cites"}, "alice").Key
	home := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Where both documents were indexed"}, "alice").Key
	away := createAdvancingIssue(t, handler, map[string]any{"project": "ACME", "title": "Where the first document moved"}, "alice").Key
	const shown, reusing = "00000000-0000-4000-8000-0000000000a1", "ffffffff-ffff-4fff-bfff-ffffffffffa1"
	indexed := func(document, markdown string) {
		t.Helper()
		seedExec(t, database, "write the document "+document+" of "+home, `
			insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
			values ($1::uuid, $2, 'ACME', 'cut-md', 'cut-md', 'doc', '{"kind":"user","id":"alice"}', now())`, document, home)
		ctx := t.Context()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the index of %s: %v", document, err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		blocks := []model.ArtifactBlock{{ID: "b1", Type: "paragraph", From: 0, To: len(markdown)}}
		_, won, written, err := refs.IndexBlocks(ctx, tx, versions.HeadForm, document, 1, time.Now().UTC(), markdown, blocks,
			text.ExtractAt(markdown, deps.Origins), nil, deps.Origins, refs.TypedFacts{})
		if err != nil || !won {
			t.Fatalf("index %s (won %v): %v", document, won, err)
		}
		if err := graphstore.Caused(ctx, tx, written, graphstore.NoEvent); err != nil {
			t.Fatalf("append what the index of %s stated: %v", document, err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the index of %s: %v", document, err)
		}
	}
	cut := func(document, excerpt, whole string) {
		t.Helper()
		body := map[string]any{"block_id": "b1", "excerpt": excerpt, "text": whole}
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/_test/block-cut", body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the block cut of %s: status=%d body=%s", document, response.Code, response.Body.String())
		}
	}
	indexed(shown, "A task of dispatch://"+issue+".")
	cut(shown, "- [x] <!-- -->", taskFormTask)
	seedExec(t, database, "move the first document to "+away, `update artifacts set issue_key = $2 where id = $1::uuid`, shown, away)
	indexed(reusing, "Words of another document.")
	cut(reusing, "Words of another document.", "- [x] <!-- --> words\n  # KEEP\n")

	reference := "dispatch://" + issue
	address := home + "/cut-md#b1"
	reader := referenceRowsPerson(handler, "alice", true)
	type pageRow struct {
		Node    model.GraphNode   `json:"node"`
		Excerpt *graphExcerptRead `json:"excerpt"`
	}
	var rows []pageRow
	for _, page := range readReferenceRowsPages(t, reader, "/api/v2", referenceRowsQuery(reference, "header"), 20) {
		for _, item := range page.Items {
			var row pageRow
			if err := json.Unmarshal(item, &row); err != nil {
				t.Fatalf("decode the row %s: %v", item, err)
			}
			rows = append(rows, row)
		}
	}
	var blocks []pageRow
	for _, row := range rows {
		if row.Node.Kind == "block" {
			blocks = append(blocks, row)
		}
	}
	if len(blocks) != 1 || blocks[0].Node.ID != address || blocks[0].Node.Parent == nil || blocks[0].Node.Parent.ID != shown || blocks[0].Excerpt == nil {
		t.Fatalf("the pages hold the block rows %+v; want one, the block at %s of the document %s with its excerpt", blocks, address, shown)
	}
	requireExcerptDrawing(t, "the block the page shows", *blocks[0].Excerpt, "- [x] <!-- -->", true, []int{6}, 0)

	target := "/api/v2/reference-row-count?" + referenceRowsQuery(reference, "header").Encode()
	response := reader.get(t, target)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if count := decodeBody[referencedByCountV2](t, response).Count; count != len(rows) {
		t.Errorf("the count is %d; the pages hold %d rows (%s)", count, len(rows), strings.TrimSpace(response.Body.String()))
	}
}
