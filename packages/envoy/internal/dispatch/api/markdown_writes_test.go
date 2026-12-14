package api

import (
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

// N code spans before a span of 200,000 backticks, with and without a leading span of two spaces:
// the route answers each tree with exactly pmdoc.Render's bytes, of the length the serializer
// writes, and each answer reads back with the backticks whole in one code span under the same
// marks. A tree whose Markdown passes the 1 MiB a document holds is 413 REQUEST_TOO_LARGE, and a
// small tree sent after that refusal is written.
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
	backticks := strings.Repeat("`", 200_000)
	spans := []any{code("  ", false)}
	for i := range 38 {
		spans = append(spans, code("a", i%2 == 0))
	}
	spans = append(spans, code(backticks, false))
	paragraph := func(content []any) map[string]any {
		return map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": content}}}
	}
	rendered := func(t *testing.T, tree map[string]any) string {
		t.Helper()
		encoded, err := json.Marshal(tree)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := pmdoc.FromJSON(encoded)
		if err != nil {
			t.Fatal(err)
		}
		markdown, err := pmdoc.Render(doc)
		if err != nil {
			t.Fatal(err)
		}
		return markdown
	}
	for _, row := range []struct {
		name    string
		content []any
		size    int
	}{
		{"with the leading span of spaces", spans, 200_197},
		{"without the leading span of spaces", spans[1:], 200_193},
	} {
		tree := paragraph(row.content)
		want := rendered(t, tree)
		if len(want) != row.size {
			t.Fatalf("%s: Render wrote %d bytes, want %d", row.name, len(want), row.size)
		}
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": tree}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: the write = %d %.300s, want 200", row.name, response.Code, response.Body.String())
		}
		got := decodeBody[markdownRoundTripResponse](t, response).Markdown
		if got != want {
			t.Fatalf("%s: the route wrote %d bytes, want Render's %d bytes", row.name, len(got), len(want))
		}
		read, err := pmdoc.Parse(got)
		if err != nil || len(read.Children) != 1 || len(read.Children[0].Children) == 0 {
			t.Fatalf("%s: the written markdown does not read back as one paragraph: %v", row.name, err)
		}
		// The last one-letter code text has the backtick span's marks, so the read joins the two
		// into one text, as the editor's tree does.
		texts := read.Children[0].Children
		last := texts[len(texts)-1]
		if last.Text != "a"+backticks || len(last.Marks) != 1 || last.Marks[0].Type != "inlineCode" {
			t.Errorf("%s: the last code span reads back as %d characters under %+v, want a and the 200,000 backticks under inlineCode alone", row.name, len(last.Text), last.Marks)
		}
	}

	past := quotedDoc(100, map[string]any{"type": "code_block", "content": []any{map[string]any{"type": "text", "text": strings.TrimSuffix(strings.Repeat("x\n", 8000), "\n")}}})
	if written := len(rendered(t, past)); written <= pmdoc.MaxDocumentBytes {
		t.Fatalf("the tree past the bound writes %d bytes, want more than %d", written, pmdoc.MaxDocumentBytes)
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": past}, "alice")
	if body := decodeBody[apiErrorBody](t, response); response.Code != http.StatusRequestEntityTooLarge || body.Code != "REQUEST_TOO_LARGE" {
		t.Fatalf("a tree whose Markdown passes the bound = %d %+v, want 413 REQUEST_TOO_LARGE", response.Code, body)
	}
	small := paragraph([]any{code("a", false)})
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
