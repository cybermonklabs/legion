//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The block-cut hook writes, with no version, the cut a reference read shows for a block, and
// answers the block and its text_sha256. With no text, the block keeps its sum and its texts; with
// text, at the /api/v2 path, the block's latest recorded text becomes that text and its sum the
// text's SHA-256 (refs.BlockTextSum), and no text row is added; with text_gone, every text
// recorded of the block is deleted and its sum is kept.
func TestTheBlockCutHookWritesACutWithItsTextOrItsLoss(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	document, blocks := blockCutDocument(t, handler, "HOOK")
	paths := blockCutPaths(document.ID)
	first, second := readBlockCut(t, database, document.ID, blocks[0]), readBlockCut(t, database, document.ID, blocks[1])
	if first.texts == 0 || second.texts == 0 || first.sum == "" || second.sum == "" {
		t.Fatalf("the blocks hold %+v and %+v, want each indexed with a sum and a text", first, second)
	}
	write := func(path string, body map[string]any) blockCutAnswer {
		t.Helper()
		answer := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if answer.Code != http.StatusOK {
			t.Fatalf("POST %s %v answered %d %s, want 200", path, body, answer.Code, answer.Body.String())
		}
		return decodeBody[blockCutAnswer](t, answer)
	}

	const cut = "- [x] <!-- -->"
	answer := write(paths[0], map[string]any{"block_id": blocks[0], "excerpt": cut})
	want := storedBlockCut{excerpt: cut, sum: first.sum, latest: first.latest, texts: first.texts}
	if held := readBlockCut(t, database, document.ID, blocks[0]); answer != (blockCutAnswer{BlockID: blocks[0], TextSHA256: first.sum}) || held != want {
		t.Fatalf("a cut alone: the hook answered %+v and the block holds %+v, want %s's sum %s and %+v", answer, held, blocks[0], first.sum, want)
	}

	answer = write(paths[1], map[string]any{"block_id": blocks[0], "excerpt": cut, "text": taskFormTask})
	want = storedBlockCut{excerpt: cut, sum: refs.BlockTextSum(taskFormTask), latest: taskFormTask, texts: first.texts}
	if held := readBlockCut(t, database, document.ID, blocks[0]); answer != (blockCutAnswer{BlockID: blocks[0], TextSHA256: want.sum}) || held != want {
		t.Fatalf("a cut with its text: the hook answered %+v and the block holds %+v, want the text's sum %s and %+v", answer, held, want.sum, want)
	}

	answer = write(paths[0], map[string]any{"block_id": blocks[1], "excerpt": cut, "text_gone": true})
	want = storedBlockCut{excerpt: cut, sum: second.sum}
	if held := readBlockCut(t, database, document.ID, blocks[1]); answer != (blockCutAnswer{BlockID: blocks[1], TextSHA256: second.sum}) || held != want {
		t.Fatalf("a cut with its text gone: the hook answered %+v and the block holds %+v, want its sum %s and %+v", answer, held, second.sum, want)
	}
}

// blockCutPaths is the block-cut hook's two paths for the document whose id is document: its
// /api/v1 path and its /api/v2/_test one.
func blockCutPaths(document string) []string {
	return []string{
		"/api/v1/artifacts/" + document + "/_test/block-cut",
		"/api/v2/_test/artifacts/" + document + "/block-cut",
	}
}

// blockCutDocument creates project, and in it a project document of two paragraphs, and answers
// the document and the ids of its two blocks.
func blockCutDocument(t *testing.T, handler http.Handler, project string) (model.Artifact, []string) {
	t.Helper()
	createReferenceAPIProject(t, handler, project)
	document := createProjectDocument(t, handler, project, "Cuts", "Row one.\n\nRow two.\n")
	blocks := decodeBody[[]blockWithReferences](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/blocks", nil, "alice"))
	if len(blocks) != 2 {
		t.Fatalf("the document's blocks are %+v, want its two paragraphs", blocks)
	}
	return document, []string{blocks[0].ID, blocks[1].ID}
}

// storedBlockCut is what the database holds of one block of a document: the excerpt and the
// text_sha256 of its document_blocks row, how many texts document_block_texts records of it, and
// the latest of them, "" where none is recorded or the latest records it deleted.
type storedBlockCut struct {
	excerpt, sum, latest string
	texts                int
}

// readBlockCut is what database holds of block block of the document whose id is document.
func readBlockCut(t *testing.T, database *store.Store, document, block string) storedBlockCut {
	t.Helper()
	var held storedBlockCut
	if err := database.Pool.QueryRow(context.Background(), `
		select d.excerpt, d.text_sha256,
		       coalesce((select t.text from document_block_texts t where t.artifact_id = d.artifact_id and t.block_id = d.block_id
		                 order by t.version desc limit 1), ''),
		       (select count(*) from document_block_texts t where t.artifact_id = d.artifact_id and t.block_id = d.block_id)
		from document_blocks d where d.artifact_id = $1 and d.block_id = $2`, document, block).Scan(&held.excerpt, &held.sum, &held.latest, &held.texts); err != nil {
		t.Fatalf("read block %s of %s: %v", block, document, err)
	}
	return held
}

// The block-cut hook is a route of the test hooks alone: without Deps.TestHooks.Enabled neither
// its /api/v1 path nor its /api/v2/_test path is mounted, and each answers 404; with them, a caller
// with no identity is refused 401. Either way the block keeps its excerpt, its sum and its texts.
func TestTheBlockCutHookIsMountedOnlyUnderTestHooks(t *testing.T) {
	t.Parallel()
	for _, hooks := range []bool{false, true} {
		handler, database, _ := newTestServer(t, testServerOptions{testHooks: hooks})
		document, blocks := blockCutDocument(t, handler, "HOOK")
		before := readBlockCut(t, database, document.ID, blocks[0])
		body := map[string]any{"block_id": blocks[0], "excerpt": "- [x] <!-- -->", "text_gone": true}
		for _, path := range blockCutPaths(document.ID) {
			if !hooks {
				if answer := dispatchRequest(t, handler, http.MethodPost, path, body, "alice"); answer.Code != http.StatusNotFound {
					t.Fatalf("without the test hooks, POST %s answered %d %s, want 404", path, answer.Code, answer.Body.String())
				}
				continue
			}
			if answer := dispatchRequest(t, handler, http.MethodPost, path, body, ""); answer.Code != http.StatusUnauthorized {
				t.Fatalf("with the test hooks, POST %s from a caller with no identity answered %d %s, want 401", path, answer.Code, answer.Body.String())
			}
		}
		if after := readBlockCut(t, database, document.ID, blocks[0]); after != before {
			t.Fatalf("test hooks %v: the block holds %+v, want %+v as it was", hooks, after, before)
		}
	}
}

// The block-cut hook refuses what it cannot write, at both of its paths, and stores nothing: an
// artifact that is a file and no document is 400 NOT_DOCUMENT; a block_id the document's index
// holds no row of is 404, TARGET_NOT_FOUND at /api/v1 and BLOCK_NOT_FOUND at /api/v2
// (apicode.BlockNotFound); and a body with no block_id, one with no excerpt and one with text
// beside text_gone are 400 INVALID_BODY (a text for a block whose texts are gone is refused too:
// TestTheBlockCutHookRefusesATextOnceTheBlocksTextsAreGone).
func TestTheBlockCutHookRefusesWhatItCannotWrite(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	document, blocks := blockCutDocument(t, handler, "HOOK")
	issue := createReferenceAPIIssue(t, handler, "HOOK")
	uploaded := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]string{"name": "notes.txt"}, "notes.txt", "text/plain", []byte("a file, not a document\n"), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the issue's file: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	file := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
	if file.Kind == "doc" {
		t.Fatalf("the uploaded file is %+v, want an artifact that is no document", file)
	}
	before := readBlockCut(t, database, document.ID, blocks[0])
	for _, refusal := range []struct {
		name, artifact string
		body           map[string]any
		status         int
		v1, v2         string
	}{
		{"a file", file.ID, map[string]any{"block_id": blocks[0], "excerpt": "- [x] <!-- -->"}, http.StatusBadRequest, "NOT_DOCUMENT", "NOT_DOCUMENT"},
		{"an unknown block", document.ID, map[string]any{"block_id": "no-such-block", "excerpt": "- [x] <!-- -->"}, http.StatusNotFound, "TARGET_NOT_FOUND", "BLOCK_NOT_FOUND"},
		{"no block_id", document.ID, map[string]any{"excerpt": "- [x] <!-- -->"}, http.StatusBadRequest, "INVALID_BODY", "INVALID_BODY"},
		{"no excerpt", document.ID, map[string]any{"block_id": blocks[0]}, http.StatusBadRequest, "INVALID_BODY", "INVALID_BODY"},
		{"text beside text_gone", document.ID, map[string]any{"block_id": blocks[0], "excerpt": "- [x] <!-- -->", "text": "x", "text_gone": true}, http.StatusBadRequest, "INVALID_BODY", "INVALID_BODY"},
	} {
		paths := blockCutPaths(refusal.artifact)
		for index, code := range []string{refusal.v1, refusal.v2} {
			answer := dispatchRequest(t, handler, http.MethodPost, paths[index], refusal.body, "alice")
			if answer.Code != refusal.status || decodeBody[refusedAnswer](t, answer).Code != code {
				t.Fatalf("%s: POST %s answered %d %s, want %d %s", refusal.name, paths[index], answer.Code, answer.Body.String(), refusal.status, code)
			}
		}
	}
	if after := readBlockCut(t, database, document.ID, blocks[0]); after != before {
		t.Fatalf("after the refusals the block holds %+v, want %+v as it was", after, before)
	}
}

// A text replaces the text a block's latest recorded version holds, so once text_gone has deleted
// every text recorded of the block, a text has none to replace: at both paths the hook refuses it
// 400 INVALID_BODY, and the block keeps the cut, the sum and the empty record text_gone left it,
// rather than taking the text's sum for a text no row records.
func TestTheBlockCutHookRefusesATextOnceTheBlocksTextsAreGone(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	document, blocks := blockCutDocument(t, handler, "HOOK")
	paths := blockCutPaths(document.ID)
	const cut = "- [x] <!-- -->"
	gone := dispatchRequest(t, handler, http.MethodPost, paths[0], map[string]any{"block_id": blocks[0], "excerpt": cut, "text_gone": true}, "alice")
	if gone.Code != http.StatusOK {
		t.Fatalf("text_gone answered %d %s, want 200", gone.Code, gone.Body.String())
	}
	before := readBlockCut(t, database, document.ID, blocks[0])
	if before.texts != 0 || before.excerpt != cut || before.sum == "" {
		t.Fatalf("after text_gone the block holds %+v, want the cut, its sum and no text", before)
	}
	for _, path := range paths {
		body := map[string]any{"block_id": blocks[0], "excerpt": "- [ ] <!-- -->", "text": taskFormTask}
		answer := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if answer.Code != http.StatusBadRequest || decodeBody[refusedAnswer](t, answer).Code != "INVALID_BODY" {
			t.Fatalf("a text after text_gone: POST %s answered %d %s, want 400 INVALID_BODY", path, answer.Code, answer.Body.String())
		}
		if after := readBlockCut(t, database, document.ID, blocks[0]); after != before {
			t.Fatalf("a refused text at %s left the block holding %+v, want %+v as text_gone left it", path, after, before)
		}
	}
}
