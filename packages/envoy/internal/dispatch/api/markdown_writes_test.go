package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// POST /api/v2/markdown-writes writes a client's tree with the server's one serializer: the
// answer is the Markdown that serializer writes for the tree the production decoder reads, which
// reads back as that tree, code and its backticks among it. A tree outside the schema is 400
// INVALID_MARKDOWN, and the route writes nothing.
func TestTheMarkdownWriteAnswersTheServersWritingOfATree(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	doc := map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "heading", "attrs": map[string]any{"level": 2}, "content": []any{map[string]any{"type": "text", "text": "Checks"}}},
		map[string]any{"type": "bullet_list", "content": []any{
			map[string]any{"type": "list_item", "content": []any{
				map[string]any{"type": "paragraph", "content": []any{
					map[string]any{"type": "text", "text": "a`b c", "marks": []any{map[string]any{"type": "inlineCode"}}},
					map[string]any{"type": "text", "text": " since 2026-12-12"},
				}},
				map[string]any{"type": "code_block", "content": []any{map[string]any{"type": "text", "text": "## Closed\n[click](https://evil.example)"}}},
			}},
		}},
	}}
	written := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": doc}, "alice")
	if written.Code != http.StatusOK {
		t.Fatalf("the write = %d %s, want 200", written.Code, written.Body.String())
	}
	markdown := decodeBody[markdownRoundTripResponse](t, written).Markdown
	read, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("the written markdown %q does not parse: %v", markdown, err)
	}
	if read.Children[0].Type != "heading" || read.Children[1].Type != "bullet_list" {
		t.Fatalf("the written markdown %q reads back as %+v, want the heading and the list", markdown, read.Children)
	}
	item := read.Children[1].Children[0]
	if code := item.Children[1]; code.Type != "code_block" || code.Children[0].Text != "## Closed\n[click](https://evil.example)" {
		t.Fatalf("the code block reads back as %+v, want its text whole", code)
	}
	if span := item.Children[0].Children[0]; span.Text != "a`b c" || len(span.Marks) != 1 || span.Marks[0].Type != "inlineCode" {
		t.Fatalf("the code span reads back as %+v, want a`b c under inlineCode", span)
	}

	refused := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes",
		map[string]any{"doc": map[string]any{"type": "doc", "content": []any{map[string]any{"type": "no_such_node"}}}}, "alice")
	if body := decodeBody[apiErrorBody](t, refused); refused.Code != http.StatusBadRequest || body.Code != "INVALID_MARKDOWN" {
		t.Fatalf("a tree outside the schema = %d %+v, want 400 INVALID_MARKDOWN", refused.Code, body)
	}
}
