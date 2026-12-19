package api

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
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

// quotedDoc is a document of depth blockquotes, one inside another, around inner.
func quotedDoc(depth int, inner map[string]any) map[string]any {
	node := inner
	for range depth {
		node = map[string]any{"type": "blockquote", "content": []any{node}}
	}
	return map[string]any{"type": "doc", "content": []any{node}}
}

// innermostOfQuotes is the block inside the blockquotes doc opens one inside another at its start,
// and how many there are.
func innermostOfQuotes(doc *pmdoc.Node) (*pmdoc.Node, int) {
	node, depth := doc.Children[0], 0
	for node.Type == "blockquote" && len(node.Children) > 0 {
		node, depth = node.Children[0], depth+1
	}
	return node, depth
}

// The route holds a client's tree to what a reader reads back and to what one document may hold.
// A tree nesting the parser's 100 blocks, or its 32 typed blocks, is written and reads back; one
// nesting 101 blocks or 33 typed blocks is 400 INVALID_MARKDOWN. A typed block with no blockId,
// which the decoder takes and the serializer refuses, is 400 INVALID_MARKDOWN, not a server fault.
// Code inside 100 quotes, each of whose lines the serializer writes behind every quote's marker,
// is written and reads back while its Markdown fits the 1 MiB a document holds, and one line more
// is 413 REQUEST_TOO_LARGE, with pmdoc.Render, which has no bound, the measure of the Markdown.
func TestTheMarkdownWriteHoldsATreeToTheReadersAndTheDocumentsBounds(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	write := func(t *testing.T, what string, doc map[string]any) *pmdoc.Node {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": doc}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s = %d %.300s, want 200", what, response.Code, response.Body.String())
		}
		markdown := decodeBody[markdownRoundTripResponse](t, response).Markdown
		read, err := pmdoc.Parse(markdown)
		if err != nil {
			t.Fatalf("%s wrote %d bytes that do not read back: %v", what, len(markdown), err)
		}
		return read
	}
	refused := func(t *testing.T, what string, doc map[string]any, status int, code string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": doc}, "alice")
		if body := decodeBody[apiErrorBody](t, response); response.Code != status || body.Code != code {
			t.Errorf("%s = %d %+v, want %d %s", what, response.Code, body, status, code)
		}
	}
	paragraph := map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "deep"}}}
	if inner, depth := innermostOfQuotes(write(t, "a tree nesting 100 blocks", quotedDoc(100, paragraph))); depth != 100 || inner.Type != "paragraph" || inner.Children[0].Text != "deep" {
		t.Errorf("a tree nesting 100 blocks reads back as %s inside %d quotes, want the paragraph inside 100", inner.Type, depth)
	}
	refused(t, "a tree nesting 101 blocks", quotedDoc(101, paragraph), http.StatusBadRequest, "INVALID_MARKDOWN")
	refused(t, "a typed block with no blockId", map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "requirement", "content": []any{paragraph}},
	}}, http.StatusBadRequest, "INVALID_MARKDOWN")
	callouts := func(depth int) map[string]any {
		block := paragraph
		for i := range depth {
			block = map[string]any{"type": "callout", "attrs": map[string]any{"blockId": fmt.Sprintf("callout-%d", i)}, "content": []any{block}}
		}
		return map[string]any{"type": "doc", "content": []any{block}}
	}
	write(t, "a tree nesting 32 typed blocks", callouts(32))
	refused(t, "a tree nesting 33 typed blocks", callouts(33), http.StatusBadRequest, "INVALID_MARKDOWN")

	codeText := func(lines int) string {
		return strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 800)+"\n", lines), "\n")
	}
	quotedCode := func(lines int) map[string]any {
		return quotedDoc(100, map[string]any{"type": "code_block", "content": []any{map[string]any{"type": "text", "text": codeText(lines)}}})
	}
	size := func(lines int) int {
		t.Helper()
		encoded, err := json.Marshal(quotedCode(lines))
		if err != nil {
			t.Fatal(err)
		}
		tree, err := pmdoc.FromJSON(encoded)
		if err != nil {
			t.Fatalf("decode %d quoted code lines: %v", lines, err)
		}
		markdown, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("render %d quoted code lines: %v", lines, err)
		}
		return len(markdown)
	}
	perLine := size(2) - size(1)
	under := 1 + (pmdoc.MaxDocumentBytes-size(1))/perLine
	if fits, past := size(under), size(under+1); fits > pmdoc.MaxDocumentBytes || past <= pmdoc.MaxDocumentBytes {
		t.Fatalf("%d lines write %d bytes and %d write %d, want the first within %d and the second past it", under, fits, under+1, past, pmdoc.MaxDocumentBytes)
	}
	if inner, depth := innermostOfQuotes(write(t, "quoted code whose Markdown fits the bound", quotedCode(under))); depth != 100 || inner.Type != "code_block" || len(inner.Children) != 1 || inner.Children[0].Text != codeText(under) {
		t.Errorf("quoted code whose Markdown fits the bound reads back as %s inside %d quotes, want its code whole inside 100", inner.Type, depth)
	}
	refused(t, "quoted code one line past the bound", quotedCode(under+1), http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
}

// N code spans before a span of B backticks: the first writing sizes every fence by the B-backtick
// span after it, so its trial spellings are N times longer than the request, while the writing the
// serializer keeps, which sizes each fence by its own text, fits. The route answers that writing,
// pmdoc.Render's bytes; without the leading span of spaces the kept writing is the first one, past
// the document's 1 MiB, and the route answers 413 REQUEST_TOO_LARGE.
func TestTheMarkdownWriteKeepsAFittingCodeSpelling(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	code := func(text string, strong bool) map[string]any {
		marks := []any{map[string]any{"type": "inlineCode"}}
		if strong {
			marks = append(marks, map[string]any{"type": "strong"})
		}
		return map[string]any{"type": "text", "text": text, "marks": marks}
	}
	spans := []any{code("  ", false)}
	for i := range 38 {
		spans = append(spans, code("a", i%2 == 0))
	}
	spans = append(spans, code(strings.Repeat("`", 200_000), false))
	tree := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": spans}}}
	encoded, err := json.Marshal(tree)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := pmdoc.FromJSON(encoded)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pmdoc.Render(doc)
	if err != nil || len(want) != 600_197 {
		t.Fatalf("Render wrote %d bytes, %v; want 600197", len(want), err)
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": tree}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("the fitting code spelling = %d %.300s, want 200", response.Code, response.Body.String())
	}
	if got := decodeBody[markdownRoundTripResponse](t, response).Markdown; got != want {
		t.Fatalf("the fitting code spelling wrote %d bytes, want Render's %d bytes", len(got), len(want))
	}

	withoutSpaces := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": spans[1:]}}}
	response = dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": withoutSpaces}, "alice")
	if body := decodeBody[apiErrorBody](t, response); response.Code != http.StatusRequestEntityTooLarge || body.Code != "REQUEST_TOO_LARGE" {
		t.Errorf("the oversized kept first writing = %d %+v, want 413 REQUEST_TOO_LARGE", response.Code, body)
	}
	small := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{code("a", false)}}}}
	if response = dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": small}, "alice"); response.Code != http.StatusOK {
		t.Errorf("a small tree after the refusal = %d %.300s, want 200", response.Code, response.Body.String())
	}
}

// The switch's daemon writes close-wait.md by sending record.CloseWaitDocument's tree to this
// route. testdata/close-wait-trees-a5ff59b6.jsonl.gz holds that builder's trees at #8766's head
// a5ff59b6a1cfb27b9401fd0f2d91444bc6087168, one stored wait varied one parameter at a time from 0
// up, doubling, while the request fits 1 MiB: checks, issues beneath and open children, pull
// requests, defects, a check id and reason of growing backtick runs in inline code, and a defect
// text of growing backtick runs in a code block. The route answers each with pmdoc.Render's bytes.
func TestTheMarkdownWriteWritesEveryCloseWaitTree(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	file, err := os.Open("testdata/close-wait-trees-a5ff59b6.jsonl.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	unzipped, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	rows := json.NewDecoder(unzipped)
	written := 0
	for rows.More() {
		var row struct {
			Family string          `json:"family"`
			N      int             `json:"n"`
			Tree   json.RawMessage `json:"tree"`
		}
		if err := rows.Decode(&row); err != nil {
			t.Fatal(err)
		}
		doc, err := pmdoc.FromJSON(row.Tree)
		if err != nil {
			t.Fatalf("%s at %d: decode: %v", row.Family, row.N, err)
		}
		want, err := pmdoc.Render(doc)
		if err != nil {
			t.Fatalf("%s at %d: Render: %v", row.Family, row.N, err)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": row.Tree}, "alice")
		switch {
		case len(want) > pmdoc.MaxDocumentBytes:
			if response.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("%s at %d: Markdown of %d bytes answered %d, want 413", row.Family, row.N, len(want), response.Code)
			}
		case response.Code != http.StatusOK:
			t.Errorf("%s at %d: answered %d %.300s, want 200", row.Family, row.N, response.Code, response.Body.String())
		case decodeBody[markdownRoundTripResponse](t, response).Markdown != want:
			t.Errorf("%s at %d: wrote other bytes than Render's %d", row.Family, row.N, len(want))
		default:
			written++
		}
	}
	if written == 0 {
		t.Error("the fixture holds no close-wait tree the route wrote")
	}
}

// Every document of the parser's corpus, sent to the route as the ProseMirror tree pmdoc.Parse
// makes of it (Node.JSON), is answered with the bytes pmdoc.Render writes for that tree in process.
// A tree whose JSON holds U+0000 is refused 400 NUL_CHARACTER by the JSON decode every route of
// that kind shares, before the route reads it, so it is counted apart and held to that refusal.
func TestTheMarkdownWriteAnswersRenderForEveryCorpusTree(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	written, nul := 0, 0
	for _, path := range markdownCorpus(t) {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		tree, err := pmdoc.Parse(string(text))
		if err != nil {
			t.Errorf("%s: the parser refuses a corpus document: %v", path, err)
			continue
		}
		encoded, err := tree.JSON()
		if err != nil {
			t.Fatalf("%s: encode the tree: %v", path, err)
		}
		want, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("%s: Render: %v", path, err)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": json.RawMessage(encoded)}, "alice")
		switch {
		case bytes.Contains(encoded, []byte(`\u0000`)):
			if body := decodeBody[apiErrorBody](t, response); response.Code != http.StatusBadRequest || body.Code != "NUL_CHARACTER" {
				t.Errorf("%s: a tree holding U+0000 = %d %+v, want 400 NUL_CHARACTER", path, response.Code, body)
			}
			nul++
		case response.Code != http.StatusOK:
			t.Errorf("%s: answered %d %.300s, want 200", path, response.Code, response.Body.String())
		case decodeBody[markdownRoundTripResponse](t, response).Markdown != want:
			t.Errorf("%s: wrote other bytes than Render's %d", path, len(want))
		default:
			written++
		}
	}
	if written == 0 {
		t.Fatal("the route wrote no corpus tree")
	}
	t.Logf("wrote %d corpus trees with Render's bytes; %d holding U+0000 were refused by the JSON decode", written, nul)
}
