package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// boundSamples is how many times the bound test times each request; it keeps the least.
const boundSamples = 3

// boundTree is a tree the bound test sends to POST /api/v2/markdown-writes, as the request body it
// sends.
type boundTree struct {
	name string
	body []byte
}

// boundBody is the request body that sends doc to the Markdown write.
func boundBody(t *testing.T, doc any) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{"doc": doc})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// renderOf is what pmdoc.Render writes for the tree that body, a request to the Markdown write,
// sends.
func renderOf(t *testing.T, body []byte) string {
	t.Helper()
	var sent struct {
		Doc json.RawMessage `json:"doc"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.FromJSON(sent.Doc)
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	return markdown
}

// timedRequest serves one request of body to target as alice and answers its response and how long
// the handler took. The request is built before the clock starts, so the time is the server's.
func timedRequest(t *testing.T, handler http.Handler, target string, body []byte) (*httptest.ResponseRecorder, time.Duration) {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, target, json.RawMessage(body), "alice")
	response := httptest.NewRecorder()
	start := time.Now()
	handler.ServeHTTP(response, request)
	return response, time.Since(start)
}

// A tree at each of the Markdown write's input bounds is written in no more time than an upload of
// the Markdown the route answers for it takes, as a new document: an upload of the same bytes, so of
// the same size. The route adds no work to what an upload of its answer does.
//
// The trees: 100 blocks nested one inside another and 32 typed blocks nested so, the most the parser
// reads back; code inside 100 quotes of the most lines whose Markdown fits the 1 MiB one document
// holds, each line written behind every quote's marker, from a request of about 840 KB; one
// paragraph whose request is the most bytes a JSON body holds; the 40 code spans that end in 200,000
// backticks, whose first writing sizes every fence by the last span, 8 MB, while the 600,197 bytes
// kept fit; 1,000 linked texts that alternate strong, each holding a `[`, which the renderer writes
// in every spelling; and 500 code spans that alternate plain and strong before 700,000 letters.
//
// Each time is the least of boundSamples, the write's and the upload's taken in turn, so one pause
// of the scheduler does not decide a comparison. Negative control: the trees one step past each
// bound - 101 blocks, 33 typed blocks, one line of quoted code more, one byte of request more, and
// the code spans without their leading span of spaces, whose kept writing is the first one, past
// 1 MiB - are each refused, 400 INVALID_MARKDOWN or 413 REQUEST_TOO_LARGE, also in no more time
// than the upload of the Markdown of the tree at that bound.
func TestTheMarkdownWriteOfATreeAtItsBoundsTakesNoLongerThanItsUpload(t *testing.T) {
	// Not parallel: it times requests, which a test running beside it would slow.
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	paragraph := map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "deep"}}}
	callouts := func(depth int) map[string]any {
		block := paragraph
		for i := range depth {
			block = map[string]any{"type": "callout", "attrs": map[string]any{"blockId": fmt.Sprintf("callout-%d", i)}, "content": []any{block}}
		}
		return map[string]any{"type": "doc", "content": []any{block}}
	}
	codeText := func(lines int) string {
		return strings.TrimSuffix(strings.Repeat(strings.Repeat("x", 800)+"\n", lines), "\n")
	}
	quotedCode := func(lines int) map[string]any {
		return quotedDoc(100, map[string]any{"type": "code_block", "content": []any{map[string]any{"type": "text", "text": codeText(lines)}}})
	}
	rendered := func(doc map[string]any) string {
		t.Helper()
		return renderOf(t, boundBody(t, doc))
	}
	perLine := len(rendered(quotedCode(2))) - len(rendered(quotedCode(1)))
	lines := 1 + (pmdoc.MaxDocumentBytes-len(rendered(quotedCode(1))))/perLine
	if fits, past := len(rendered(quotedCode(lines))), len(rendered(quotedCode(lines+1))); fits > pmdoc.MaxDocumentBytes || past <= pmdoc.MaxDocumentBytes {
		t.Fatalf("%d quoted lines write %d bytes and %d write %d, want the first within %d and the second past it", lines, fits, lines+1, past, pmdoc.MaxDocumentBytes)
	}
	text := func(letters int) map[string]any {
		return map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": []any{
			map[string]any{"type": "text", "text": strings.Repeat("a", letters)},
		}}}}
	}
	letters := int(maxJSONRequestBytes) - len(boundBody(t, text(0)))
	if size := len(boundBody(t, text(letters))); size != int(maxJSONRequestBytes) {
		t.Fatalf("the paragraph's request is %d bytes, want %d", size, maxJSONRequestBytes)
	}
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
	inParagraph := func(content []any) map[string]any {
		return map[string]any{"type": "doc", "content": []any{map[string]any{"type": "paragraph", "content": content}}}
	}
	var linked []any
	for i := range 1_000 {
		marks := []any{map[string]any{"type": "link", "attrs": map[string]any{"href": "https://example.com/"}}}
		if i%2 == 0 {
			marks = append(marks, map[string]any{"type": "strong"})
		}
		linked = append(linked, map[string]any{"type": "text", "text": "a[", "marks": marks})
	}
	var alternating []any
	for i := range 499 {
		alternating = append(alternating, code("a", i%2 == 0))
	}
	alternating = append(alternating, code(strings.Repeat("b", 700_000), false))

	atBounds := []boundTree{
		{"100 nested blocks", boundBody(t, quotedDoc(100, paragraph))},
		{"32 nested typed blocks", boundBody(t, callouts(32))},
		{"code inside 100 quotes whose Markdown fits 1 MiB", boundBody(t, quotedCode(lines))},
		{"a paragraph whose request is the JSON body limit", boundBody(t, text(letters))},
		{"40 code spans that end in 200,000 backticks", boundBody(t, inParagraph(spans))},
		{"1,000 linked texts that alternate strong", boundBody(t, inParagraph(linked))},
		{"500 code spans that alternate strong before 700,000 letters", boundBody(t, inParagraph(alternating))},
	}
	pastBounds := []struct {
		boundTree
		at     int
		status int
		code   string
	}{
		{boundTree{"101 nested blocks", boundBody(t, quotedDoc(101, paragraph))}, 0, http.StatusBadRequest, "INVALID_MARKDOWN"},
		{boundTree{"33 nested typed blocks", boundBody(t, callouts(33))}, 1, http.StatusBadRequest, "INVALID_MARKDOWN"},
		{boundTree{"code inside 100 quotes one line past 1 MiB", boundBody(t, quotedCode(lines+1))}, 2, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"},
		{boundTree{"a paragraph whose request is one byte past the JSON body limit", boundBody(t, text(letters+1))}, 3, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"},
		{boundTree{"the 40 code spans without the span of spaces", boundBody(t, inParagraph(spans[1:]))}, 4, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE"},
	}

	uploads := 0
	upload := func(t *testing.T, markdown string) time.Duration {
		t.Helper()
		uploads++
		body, err := json.Marshal(map[string]any{"name": fmt.Sprintf("bound-%d.md", uploads), "content": markdown})
		if err != nil {
			t.Fatal(err)
		}
		response, took := timedRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", body)
		if response.Code != http.StatusCreated {
			t.Fatalf("the upload of the %d bytes the route wrote = %d %.300s, want 201", len(markdown), response.Code, response.Body.String())
		}
		return took
	}
	uploadTimes := make([]time.Duration, len(atBounds))
	for index, tree := range atBounds {
		t.Run(tree.name, func(t *testing.T) {
			written, _ := timedRequest(t, handler, "/api/v2/markdown-writes", tree.body)
			if written.Code != http.StatusOK {
				t.Fatalf("the write = %d %.300s, want 200", written.Code, written.Body.String())
			}
			markdown := decodeBody[markdownRoundTripResponse](t, written).Markdown
			if want := renderOf(t, tree.body); markdown != want {
				t.Fatalf("the write answered %d bytes, want Render's %d", len(markdown), len(want))
			}
			write, uploaded := time.Duration(1<<62), time.Duration(1<<62)
			for range boundSamples {
				response, took := timedRequest(t, handler, "/api/v2/markdown-writes", tree.body)
				if response.Code != http.StatusOK {
					t.Fatalf("a timed write = %d %.300s, want 200", response.Code, response.Body.String())
				}
				write = min(write, took)
				uploaded = min(uploaded, upload(t, markdown))
			}
			uploadTimes[index] = uploaded
			t.Logf("request %d bytes, Markdown %d bytes: write %v, upload %v", len(tree.body), len(markdown), write, uploaded)
			if write > uploaded {
				t.Errorf("the write took %v, longer than the upload of its %d bytes, %v", write, len(markdown), uploaded)
			}
		})
	}
	for _, tree := range pastBounds {
		t.Run(tree.name, func(t *testing.T) {
			if uploadTimes[tree.at] == 0 {
				t.Fatalf("%s was not uploaded, so the refusal has no time to be held to", atBounds[tree.at].name)
			}
			refusal := time.Duration(1 << 62)
			for range boundSamples {
				response, took := timedRequest(t, handler, "/api/v2/markdown-writes", tree.body)
				if body := decodeBody[apiErrorBody](t, response); response.Code != tree.status || body.Code != tree.code {
					t.Fatalf("= %d %+v, want %d %s", response.Code, body, tree.status, tree.code)
				}
				refusal = min(refusal, took)
			}
			t.Logf("request %d bytes: refused in %v; the upload at the bound (%s) took %v", len(tree.body), refusal, atBounds[tree.at].name, uploadTimes[tree.at])
			if refusal > uploadTimes[tree.at] {
				t.Errorf("the refusal took %v, longer than the upload at the bound, %v", refusal, uploadTimes[tree.at])
			}
		})
	}
	small := boundBody(t, inParagraph([]any{map[string]any{"type": "text", "text": "small"}}))
	if response, _ := timedRequest(t, handler, "/api/v2/markdown-writes", small); response.Code != http.StatusOK {
		t.Errorf("a small tree after the refusals = %d %.300s, want 200", response.Code, response.Body.String())
	}
}
