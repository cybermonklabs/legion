package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// TestALargeDocumentThatKeepsItsLinksIsStoredAsTheBaseStoresIt: a linked image keeps its link,
// which the base, the build before linked images, drops, and no write the base takes is refused
// for it. A write whose rendering with its images' links passes what one document may hold, by its
// bytes or by its elements, where its rendering without them fits, is stored as the base stores
// it, every image without its link: an upload of a new document, an upload over a document, and an
// edit. Each stored text is the head's own base form of the write (pmdoc.BaseForm) and the text
// written in the row, which running each row's markdown through ParseForWrite and Render at the
// base gives byte for byte. An upload past the bound in either form is refused 413 CAP_EXCEEDED in
// the base's words, and an upload of linked images that fits with its links keeps every link. At
// the base every row but the last passes, since the base stores each image without its link; a
// build that wrote every write in its own form refused the first four 413, and the fifth in the
// words of its rendering with the link.
func TestALargeDocumentThatKeepsItsLinksIsStoredAsTheBaseStoresIt(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	upload := func(t *testing.T, name, markdown string) *httptest.ResponseRecorder {
		return multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": name}, name, "text/markdown", []byte(markdown), "alice")
	}
	uploaded := func(t *testing.T, name, markdown string) string {
		t.Helper()
		response := upload(t, name, markdown)
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s of %d bytes: status=%d body=%.400s, want 201", name, len(markdown), response.Code, response.Body.String())
		}
		return decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, response).Artifact.ID
	}
	// baseForm is the text the head's own base form of markdown renders: the tree its write parse
	// reads without any image's link (pmdoc.BaseForm). It checks the bound the row turns on: the
	// markdown is one an upload may send, its rendering with the links passes what a document may
	// hold, and its rendering without them fits.
	baseForm := func(t *testing.T, markdown string) string {
		t.Helper()
		tree, err := pmdoc.ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatalf("parse: %v", err)
		}
		head, err := pmdoc.Render(tree)
		if err != nil {
			t.Fatalf("render: %v", err)
		}
		base, err := pmdoc.Render(pmdoc.BaseForm.Tree(tree))
		if err != nil {
			t.Fatalf("render the base's form: %v", err)
		}
		sent, kept, dropped := pmdoc.MeasureDocument(markdown), pmdoc.MeasureDocument(head), pmdoc.MeasureDocument(base)
		if sent.TooLong() || sent.TooHeavy() || !kept.TooLong() && !kept.TooHeavy() || dropped.TooLong() || dropped.TooHeavy() {
			t.Fatalf("sent %+v, rendered %+v with its links and %+v without, want only the rendering with its links past a bound", sent, kept, dropped)
		}
		return base
	}
	// A destination's `\&amp;` is the text `&amp;`, which the renderer writes `&amp;amp;` so that it
	// reads back as that text: six bytes sent are nine stored with the link.
	escaped := strings.Repeat(`\&amp;`, 1000)
	linkedImages := func(count int, destination string) string {
		return strings.Repeat("[![](i)]("+destination+")\n\n", count)
	}
	pictures := func(count int) string { return strings.Repeat("![](i)\n\n", count) }
	for _, test := range []struct {
		name, markdown, stored string
		over                   bool
	}{
		// 703,404 bytes sent, 1,054,403 rendered with the links, 935 without.
		{"bytes.md", linkedImages(117, escaped), strings.TrimSuffix(pictures(117), "\n"), false},
		// The same over a document that holds a line of text.
		{"replaced.md", linkedImages(117, escaped), strings.TrimSuffix(pictures(117), "\n"), true},
		// 9,320 linked images beside 64 paragraphs of `a_`, whose `_` the rendering escapes: 65,496
		// elements sent, 65,560 rendered with the links, 56,240 without.
		{"elements.md", linkedImages(9320, "v") + strings.Repeat("a_\n\n", 64), pictures(9320) + strings.TrimSuffix(strings.Repeat("a\\_\n\n", 64), "\n"), false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if want := baseForm(t, test.markdown); want != test.stored {
				t.Fatalf("the head's base form renders %d bytes, want the base's %d", len(want), len(test.stored))
			}
			if test.over {
				uploaded(t, test.name, "A line of text.\n")
			}
			id := uploaded(t, test.name, test.markdown)
			if got := documentMarkdown(t, handler, id); got != test.stored {
				t.Errorf("/text reads %d bytes opening %.80q, want the base's %d bytes opening %.80q", len(got), got, len(test.stored), test.stored)
			}
		})
	}

	// 104 linked images take a document to 937,247 bytes with their links, which it holds; an edit
	// adding 150,000 bytes of prose takes it to 1,087,248 with them and 150,832 without.
	t.Run("an edit", func(t *testing.T) {
		prose := strings.TrimSpace(strings.Repeat("word ", 30_000))
		edited := uploaded(t, "edited.md", linkedImages(104, escaped))
		if got, want := documentMarkdown(t, handler, edited), strings.TrimSuffix(linkedImages(104, strings.ReplaceAll(escaped, `\&amp;`, "&amp;amp;")), "\n"); got != want {
			t.Fatalf("the document of linked images reads %d bytes, want its links' %d", len(got), len(want))
		}
		stored := pictures(104) + prose + "\n"
		if want := baseForm(t, linkedImages(104, escaped)+prose+"\n"); want != stored {
			t.Fatalf("the head's base form renders %d bytes, want the base's %d", len(want), len(stored))
		}
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+edited+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": prose}},
		}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("the edit past the bound with the links: status=%d body=%.400s, want 200", response.Code, response.Body.String())
		}
		if got := documentMarkdown(t, handler, edited); got != stored {
			t.Errorf("after the edit /text reads %d bytes opening %.80q, want the base's %d bytes opening %.80q", len(got), got, len(stored), stored)
		}
	})

	// 16,000 headings and a linked image: 1,040,013 bytes sent, 1,056,012 rendered with the link and
	// 1,056,007 without, which the base refuses in those words.
	t.Run("past the bound either way", func(t *testing.T) {
		heading := "# " + strings.Repeat("a", 62) + "\n"
		if response := upload(t, "past.md", strings.Repeat(heading, 16_000)+"\n[![](i)](v)\n"); !refusedTooLarge(t, response) ||
			!strings.Contains(response.Body.String(), "this change would make the document's markdown 1056007 bytes") {
			t.Fatalf("status=%d body=%.400s, want 413 CAP_EXCEEDED naming the base's 1,056,007 bytes", response.Code, response.Body.String())
		}
	})

	t.Run("linked images that fit", func(t *testing.T) {
		kept := "[![x](i.png)](https://u.com/a \"t\")\n\n[![](j.png)](https://u.com/b)\n"
		if got := documentMarkdown(t, handler, uploaded(t, "kept.md", kept)); got != kept {
			t.Errorf("/text reads %q, want every link kept: %q", got, kept)
		}
	})
}
