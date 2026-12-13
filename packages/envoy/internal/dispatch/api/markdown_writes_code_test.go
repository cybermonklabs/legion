package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A discarded writing can repeat a suffix's long backtick fence at every code span. The bound
// must stop that writing, not refuse the fitting writing the serializer keeps instead.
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
		t.Fatalf("fitting code spelling = %d %.300s, want 200", response.Code, response.Body.String())
	}
	if got := decodeBody[markdownRoundTripResponse](t, response).Markdown; got != want {
		t.Fatalf("fitting code spelling wrote %d bytes, want Render's %d bytes", len(got), len(want))
	}

	withoutSpaces := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": spans[1:]}}}
	response = dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": withoutSpaces}, "alice")
	if body := decodeBody[apiErrorBody](t, response); response.Code != http.StatusRequestEntityTooLarge || body.Code != "REQUEST_TOO_LARGE" {
		t.Errorf("the oversized kept first writing = %d %+v, want 413 REQUEST_TOO_LARGE", response.Code, body)
	}

	// The fallback that loses a mark beside U+0085 is the serializer's answer too, not a size
	// refusal. Keep that choice rather than requiring every fitting spelling to read back.
	fallback := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{
		map[string]any{"type": "text", "text": "marked\u0085", "marks": []any{map[string]any{"type": "strong"}}},
		map[string]any{"type": "text", "text": "after"},
	}}}}
	encoded, _ = json.Marshal(fallback)
	doc, err = pmdoc.FromJSON(encoded)
	if err != nil {
		t.Fatal(err)
	}
	want, err = pmdoc.Render(doc)
	if err != nil {
		t.Fatal(err)
	}
	response = dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": fallback}, "alice")
	if response.Code != http.StatusOK || decodeBody[markdownRoundTripResponse](t, response).Markdown != want {
		t.Fatalf("the U+0085 fallback = %d %.300s, want Render's %q", response.Code, response.Body.String(), want)
	}

	tooLarge := map[string]any{"type": "doc", "content": []any{map[string]any{"type": "code_block", "content": []any{
		map[string]any{"type": "text", "text": strings.Repeat("`", pmdoc.MaxDocumentBytes/2)},
	}}}}
	response = dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": tooLarge}, "alice")
	if body := decodeBody[apiErrorBody](t, response); response.Code != http.StatusRequestEntityTooLarge || body.Code != "REQUEST_TOO_LARGE" {
		t.Errorf("genuinely oversized Markdown = %d %+v, want 413 REQUEST_TOO_LARGE", response.Code, body)
	}
	response = dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": fallback}, "alice")
	if response.Code != http.StatusOK {
		t.Errorf("the request after a size refusal = %d %.300s, want 200", response.Code, response.Body.String())
	}
}

func TestTheMarkdownWriteHoldsTypedNestingToTheReadersBound(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, depth := range []int{32, 33} {
		t.Run(fmt.Sprint(depth), func(t *testing.T) {
			block := map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "nested"}}}
			for i := range depth {
				block = map[string]any{"type": "callout", "attrs": map[string]any{"blockId": fmt.Sprintf("callout-%d", i)}, "content": []any{block}}
			}
			tree := map[string]any{"type": "doc", "content": []any{block}}
			response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/markdown-writes", map[string]any{"doc": tree}, "alice")
			if depth == 33 {
				if body := decodeBody[apiErrorBody](t, response); response.Code != http.StatusBadRequest || body.Code != "INVALID_MARKDOWN" {
					t.Errorf("33 typed blocks = %d %+v, want 400 INVALID_MARKDOWN", response.Code, body)
				}
				return
			}
			if response.Code != http.StatusOK {
				t.Fatalf("32 typed blocks = %d %.300s, want 200", response.Code, response.Body.String())
			}
			if _, err := pmdoc.Parse(decodeBody[markdownRoundTripResponse](t, response).Markdown); err != nil {
				t.Fatalf("32 typed blocks do not read back: %v", err)
			}
		})
	}
}
