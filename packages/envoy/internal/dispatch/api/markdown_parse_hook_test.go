package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// markdownParseHookPaths are the parse hook's two paths, its /api/v1 declaration and the
// /api/v2/_test path the router serves it at too.
var markdownParseHookPaths = []string{"/api/v1/markdown/_test/parse", "/api/v2/_test/markdown/parse"}

// The parse hook answers the tree the server's parse makes of a text before an upload takes
// anything off it: an anchor span reads as the comment mark it is, which an upload strips. A text
// the parse refuses is refused as an upload of it is, in status and code.
func TestTheParseHookAnswersTheParseBeforeTheUploadStripsIt(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithTestHooks(t)
	const anchored = "before <span data-proof=\"comment\" data-id=\"c1\" data-by=\"user:alice\">marked</span> after\n"
	const refused = "<div>\nblock HTML\n</div>\n"
	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{"markdown": refused}, "alice")
	uploadRefusal := decodeBody[apiErrorBody](t, upload)
	if upload.Code != http.StatusBadRequest || uploadRefusal.Code != "INVALID_MARKDOWN" {
		t.Fatalf("the upload's round trip of block HTML = %d %+v, want 400 INVALID_MARKDOWN", upload.Code, uploadRefusal)
	}
	for _, path := range markdownParseHookPaths {
		t.Run(path, func(t *testing.T) {
			parsed := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": anchored}, "alice")
			if parsed.Code != http.StatusOK {
				t.Fatalf("the hook = %d %s, want 200", parsed.Code, parsed.Body.String())
			}
			answer := decodeBody[struct {
				Doc json.RawMessage `json:"doc"`
			}](t, parsed)
			if _, err := pmdoc.FromJSON(answer.Doc); err != nil {
				t.Fatalf("the hook's doc %s is no tree of the schema: %v", answer.Doc, err)
			}
			if !holdsCommentMark(t, answer.Doc, "marked", "c1") {
				t.Errorf("the hook's doc %s holds no proofComment c1 over \"marked\": the anchor span was stripped", answer.Doc)
			}

			refusal := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": refused}, "alice")
			if got := decodeBody[apiErrorBody](t, refusal); refusal.Code != upload.Code || got.Code != uploadRefusal.Code {
				t.Errorf("the hook refused block HTML %d %s, want the upload's %d %s", refusal.Code, got.Code, upload.Code, uploadRefusal.Code)
			}

			unauthenticated := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": anchored}, "")
			if unauthenticated.Code != http.StatusUnauthorized {
				t.Errorf("no credential = %d %s, want 401", unauthenticated.Code, unauthenticated.Body.String())
			}
		})
	}
}

// holdsCommentMark reports whether a text node of doc, a tree's JSON, reads text under a
// proofComment mark of id.
func holdsCommentMark(t *testing.T, doc json.RawMessage, text, id string) bool {
	t.Helper()
	type node struct {
		Type  string `json:"type"`
		Text  string `json:"text"`
		Marks []struct {
			Type  string `json:"type"`
			Attrs struct {
				ID string `json:"id"`
			} `json:"attrs"`
		} `json:"marks"`
		Content []node `json:"content"`
	}
	var root node
	if err := json.Unmarshal(doc, &root); err != nil {
		t.Fatalf("read the hook's doc %s: %v", doc, err)
	}
	var holds func(node) bool
	holds = func(n node) bool {
		if n.Type == "text" && n.Text == text {
			for _, mark := range n.Marks {
				if mark.Type == "proofComment" && mark.Attrs.ID == id {
					return true
				}
			}
		}
		for _, child := range n.Content {
			if holds(child) {
				return true
			}
		}
		return false
	}
	return holds(root)
}

// The parse hook reads no record, but a server without test hooks mounts neither path.
func TestTheParseHookIsAbsentWithoutTestHooks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, path := range markdownParseHookPaths {
		if response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": "x\n"}, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("%s without test hooks = %d %s, want 404", path, response.Code, response.Body.String())
		}
	}
}
