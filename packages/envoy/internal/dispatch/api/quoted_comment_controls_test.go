package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// These two rows also run against main, where the served tree does not carry the live IDs.
func TestAQuotedCommentReachesOnlyThisBuild(t *testing.T) {
	t.Parallel()
	handler, documents, key, id, _, second, quote, token := swapQuotedControlTwins(t)
	path := "/api/v2/issues/" + key + "/quoted-comments"
	posted := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
		"body": "The original second paragraph",
		"quoted": map[string]any{"artifact": "spec", "quote": quote, "token": token,
			"place": map[string]string{"first_block": second, "last_block": second, "prefix": "", "suffix": ""}},
	}, "alice")
	requireQuotedControlMark(t, documents, posted, path, id, second, quote)
}

func TestTheAnchorOfMainStillMarksTheCurrentOrdinal(t *testing.T) {
	t.Parallel()
	handler, documents, key, id, first, _, quote, _ := swapQuotedControlTwins(t)
	path := "/api/v2/issues/" + key + "/comments"
	posted := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
		"body":   "The current second paragraph",
		"anchor": map[string]any{"artifact": "spec", "quote": quote, "occurrence": 1},
	}, "alice")
	requireQuotedControlMark(t, documents, posted, path, id, first, quote)
}

func swapQuotedControlTwins(t *testing.T) (handler http.Handler, documents *docs.Service, key, id, first, second, quote, token string) {
	t.Helper()
	handler, _ = newInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: pastTheRun})
		testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
		return documents
	})
	quote = "left hit right"
	issue := createInteractionIssue(t, handler, "TEST", t.Name(), quote+"\n\n"+quote+"\n")
	key, id = issue.Key, issue.PrimaryArtifactID
	base := "/api/v1/artifacts/" + id
	read := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		res := dispatchRequest(t, handler, http.MethodGet, base+path, nil, "alice")
		if res.Code != http.StatusOK {
			t.Fatalf("GET %s%s: status=%d body=%s", base, path, res.Code, res.Body.String())
		}
		return res
	}
	blocks := decodeBody[[]model.ArtifactBlock](t, read("/blocks"))
	if len(blocks) != 2 || blocks[0].ID == "" || blocks[1].ID == "" || blocks[0].ID == blocks[1].ID {
		t.Fatalf("need two blocks with different IDs, got %+v", blocks)
	}
	first, second = blocks[0].ID, blocks[1].ID
	type answer struct {
		Token string `json:"token"`
	}
	token = decodeBody[answer](t, read("/text")).Token
	edit := dispatchRequest(t, handler, http.MethodPost, base+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "move", "block": second, "before": "start"}},
	}, "alice")
	if edit.Code != http.StatusOK {
		t.Fatalf("swap two identical blocks: status=%d body=%s", edit.Code, edit.Body.String())
	}
	swapped := decodeBody[[]model.ArtifactBlock](t, read("/blocks"))
	if len(swapped) != 2 || swapped[0].ID != second || swapped[1].ID != first {
		t.Fatalf("blocks after swap = %+v, want %q then %q", swapped, second, first)
	}
	if after := decodeBody[answer](t, read("/text")).Token; token == "" || token != after {
		t.Fatalf("token before the swap = %q, after = %q, want the same token", token, after)
	}
	return
}

func requireQuotedControlMark(t *testing.T, documents *docs.Service, posted *httptest.ResponseRecorder, path, artifact, block, quote string) {
	t.Helper()
	if posted.Code != http.StatusCreated {
		t.Fatalf("POST %s: status=%d body=%s, want 201 with a mark on the quoted block", path, posted.Code, strings.TrimSpace(posted.Body.String()))
	}
	comment := decodeBody[model.Comment](t, posted)
	a := comment.Anchor
	if a == nil || a.ArtifactID != artifact || a.BlockID == nil || *a.BlockID != block || a.MarkID == "" || a.Quote != quote {
		t.Fatalf("comment anchor = %#v, want a mark on block %q for %q", a, block, quote)
	}
	marked, err := documents.VerifyMark(t.Context(), artifact, docs.MarkComment, a.MarkID)
	if err != nil || marked.BlockID != block || marked.Quote != quote {
		t.Fatalf("live mark %q = %+v, %v; want block %q reading %q", a.MarkID, marked, err, block, quote)
	}
}
