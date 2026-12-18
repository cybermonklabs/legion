package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func createArtifactIssue(t *testing.T, handler http.Handler) model.Issue {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Artifact issue",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[model.Issue](t, response)
}

func TestUploadArtifactJSONCreatesDocumentVersionOne(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "architect-spec.md", "content": "# Spec\n", "summary": "Initial spec",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create JSON artifact: status=%d body=%s", response.Code, response.Body.String())
	}
	upload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, response)
	if upload.Artifact.Kind != "doc" || upload.Artifact.Primary || upload.Version.Number != 1 {
		t.Fatalf("JSON artifact = %#v version=%#v, want non-primary document version 1", upload.Artifact, upload.Version)
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Spec\n"`) {
		t.Fatalf("read JSON artifact text: status=%d body=%s", text.Code, text.Body.String())
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"type":"artifact.created"`) {
		t.Fatalf("JSON artifact events: status=%d body=%s", events.Code, events.Body.String())
	}
}

func TestUploadArtifactRejectsPrimaryFlag(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	path := "/api/v1/issues/" + issue.Key + "/artifacts"

	assertRejected := func(t *testing.T, name string, responseCode int, body string, artifactName string) {
		t.Helper()
		if responseCode != http.StatusBadRequest || !strings.Contains(body, `"code":"ARTIFACT_INPUT"`) || !strings.Contains(body, "fixed at issue creation") {
			t.Fatalf("%s primary flag: status=%d body=%s", name, responseCode, body)
		}
		list := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if list.Code != http.StatusOK {
			t.Fatalf("list artifacts after %s primary flag: status=%d body=%s", name, list.Code, list.Body.String())
		}
		for _, artifact := range decodeBody[[]model.Artifact](t, list) {
			if artifact.Name == artifactName {
				t.Fatalf("%s primary flag created artifact %#v", name, artifact)
			}
		}
	}

	for _, test := range []struct {
		name    string
		primary any
	}{
		{name: "true", primary: true},
		{name: "false", primary: false},
		{name: "null", primary: nil},
	} {
		t.Run("JSON "+test.name, func(t *testing.T) {
			artifactName := "json-primary-" + test.name + ".md"
			response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
				"name": artifactName, "content": "# JSON primary\n", "primary": test.primary,
			}, "alice")
			assertRejected(t, "JSON "+test.name, response.Code, response.Body.String(), artifactName)
		})
	}

	multipartResponse := multipartRequest(t, handler, path, map[string]string{
		"name": "multipart-primary.md", "primary": "true",
	}, "multipart-primary.md", "text/markdown", []byte("# Multipart primary\n"), "alice")
	assertRejected(t, "multipart", multipartResponse.Code, multipartResponse.Body.String(), "multipart-primary.md")
}

// A JSON upload ignores a member the route does not declare, as a newer build's client may send
// one while a release rolls out. `primary` above is still declared, so it is still refused.
func TestUploadArtifactJSONIgnoresAMemberItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)

	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "architect-spec.md", "content": "# Spec\n", "summary": "Initial spec", "template": "rfc",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("JSON upload with a member the route does not declare: status=%d body=%s", response.Code, response.Body.String())
	}
	upload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, response)
	if upload.Artifact.Kind != "doc" || upload.Version.Number != 1 || upload.Version.Summary == nil || *upload.Version.Summary != "Initial spec" {
		t.Fatalf("JSON artifact = %#v version=%#v, want document version 1 summarised %q", upload.Artifact, upload.Version, "Initial spec")
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Spec\n"`) {
		t.Fatalf("read JSON artifact text: status=%d body=%s", text.Code, text.Body.String())
	}
}

func TestPrimaryRoutesAreGone(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)

	for _, target := range []string{
		"/api/v1/artifacts/" + issue.PrimaryArtifactID + "/primary",
		"/api/v1/issues/" + issue.Key + "/artifacts/spec/primary",
	} {
		response := dispatchRequest(t, handler, http.MethodPost, target, map[string]any{}, "alice")
		if response.Code != http.StatusNotFound {
			t.Fatalf("primary route %s: status=%d body=%s, want 404", target, response.Code, response.Body.String())
		}
	}
}
func TestUploadArtifactJSONCreatesNextVersion(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	path := "/api/v1/issues/" + issue.Key + "/artifacts"

	first := dispatchRequest(t, handler, http.MethodPost, path, map[string]string{
		"name": "architect-spec.md", "content": "# Initial\n",
	}, "alice")
	if first.Code != http.StatusCreated {
		t.Fatalf("create JSON artifact: status=%d body=%s", first.Code, first.Body.String())
	}
	second := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
		"name": "architect-spec.md", "content": "# Revised\n", "summary": "Revision",
		"precondition": uploadBaseNamed(t, handler, path, "architect-spec.md"),
	}, "alice")
	if second.Code != http.StatusCreated {
		t.Fatalf("create JSON artifact version: status=%d body=%s", second.Code, second.Body.String())
	}
	upload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, second)
	if upload.Version.Number != 2 || !upload.Version.Named || upload.Version.Summary == nil || *upload.Version.Summary != "Revision" {
		t.Fatalf("JSON artifact version = %#v, want named version 2", upload.Version)
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"# Revised\n"`) {
		t.Fatalf("read revised JSON artifact: status=%d body=%s", text.Code, text.Body.String())
	}
	events := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || !strings.Contains(events.Body.String(), `"type":"artifact.version"`) {
		t.Fatalf("JSON artifact version events: status=%d body=%s", events.Code, events.Body.String())
	}
}

// A body whose content is blank makes a new document holding nothing, so under the name of a
// document that already exists it is refused: it would store a version holding nothing over the
// text that document has. Blank is blank whatever its spaces.
func TestUploadArtifactJSONRejectsBlankContent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	owner := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": "# Spec\n",
	}, "alice")
	if owner.Code != http.StatusCreated {
		t.Fatalf("create architect-spec.md: status=%d body=%s", owner.Code, owner.Body.String())
	}
	want := `"architect-spec.md" names artifact architect-spec-md (architect-spec.md), which exists; ` +
		`a write with no content makes no document and writes no version: edit it with dispatch doc-edit, ` +
		`or give the new document another name`
	for _, content := range []string{"", " \n\t "} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": "architect-spec.md", "content": content,
		}, "alice")
		body := decodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, response)
		if response.Code != http.StatusBadRequest || body.Code != "ARTIFACT_INPUT" || body.Error != want {
			t.Fatalf("blank JSON content %q: status=%d body=%s, want 400 ARTIFACT_INPUT %q", content, response.Code, response.Body.String(), want)
		}
	}
}

func TestUploadArtifactJSONReturnsCanonicalMarkdown(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": " \n# Architect spec\n ",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload nonblank JSON content: status=%d body=%s", response.Code, response.Body.String())
	}
	upload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response)
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if text.Code != http.StatusOK {
		t.Fatalf("read nonblank JSON content: status=%d body=%s", text.Code, text.Body.String())
	}
	document := decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, text)
	if document.Markdown != "# Architect spec\n" {
		t.Fatalf("stored Markdown = %q, want canonical heading", document.Markdown)
	}
}

// TestUploadArtifactJSONSpellsAReferenceLinkInline: an upload holding a
// reference-style link and its definition answers 201 and stores the link spelled inline; the
// stored document's markdown_tree and a comment's body_tree on the same text each draw a link
// mark with the same href; and both the replacement round-trip and a replacement upload of the
// same document with the same text produce the same canonical markdown.
func TestUploadArtifactJSONSpellsAReferenceLinkInline(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	const (
		content   = "See [text][ref].\n\n[ref]: https://example.com/a\n"
		canonical = "See [text](https://example.com/a).\n"
		wantHref  = "https://example.com/a"
	)

	uploadResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "ref-links.md", "content": content,
	}, "alice")
	if uploadResponse.Code != http.StatusCreated {
		t.Fatalf("upload reference-link document: status=%d body=%s, want 201", uploadResponse.Code, uploadResponse.Body.String())
	}
	upload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploadResponse)

	textResponse := treesRequest(t, handler, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", true)
	document := decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, textResponse)
	if document.Markdown != canonical {
		t.Fatalf("stored Markdown = %q, want %q", document.Markdown, canonical)
	}
	docTreeRaw, ok := valueAt(t, textResponse, "markdown_tree")
	if !ok {
		t.Fatalf("GET /text with Dispatch-Trees: 1 carries no markdown_tree: %s", textResponse.Body.String())
	}
	assertTreeHasLink(t, "markdown_tree", docTreeRaw, "text", wantHref)

	commentBody, err := json.Marshal(map[string]string{"body": content})
	if err != nil {
		t.Fatal(err)
	}
	commentReq := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", bytes.NewReader(commentBody))
	commentReq.Header.Set("Content-Type", "application/json")
	commentReq.Header.Set("X-Dispatch-User", "alice")
	commentReq.Header.Set("Dispatch-Trees", "1")
	commentResponse := httptest.NewRecorder()
	handler.ServeHTTP(commentResponse, commentReq)
	if commentResponse.Code != http.StatusCreated {
		t.Fatalf("POST comment: status=%d body=%s, want 201", commentResponse.Code, commentResponse.Body.String())
	}
	commentTreeRaw, ok := valueAt(t, commentResponse, "body_tree")
	if !ok {
		t.Fatalf("POST comment with Dispatch-Trees: 1 carries no body_tree: %s", commentResponse.Body.String())
	}
	assertTreeHasLink(t, "body_tree", commentTreeRaw, "text", wantHref)

	roundTrip := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{
		"markdown": content,
	}, "alice")
	if roundTrip.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/markdown/round-trip: status=%d body=%s, want 200", roundTrip.Code, roundTrip.Body.String())
	}
	if got := decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, roundTrip).Markdown; got != canonical {
		t.Fatalf("round-trip replacement markdown = %q, want %q", got, canonical)
	}

	artifactsPath := "/api/v1/issues/" + issue.Key + "/artifacts"
	replacement := dispatchRequest(t, handler, http.MethodPost, artifactsPath, map[string]any{
		"name":         "ref-links.md",
		"content":      content,
		"precondition": uploadBaseNamed(t, handler, artifactsPath, "ref-links.md"),
	}, "alice")
	if replacement.Code != http.StatusCreated {
		t.Fatalf("replacement upload of ref-links.md: status=%d body=%s, want 201", replacement.Code, replacement.Body.String())
	}
	afterReplace := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", nil, "alice")
	if afterReplace.Code != http.StatusOK {
		t.Fatalf("GET /text after replacement: status=%d body=%s, want 200", afterReplace.Code, afterReplace.Body.String())
	}
	if got := decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, afterReplace).Markdown; got != canonical {
		t.Fatalf("stored Markdown after replacement = %q, want %q", got, canonical)
	}
}

func assertTreeHasLink(t *testing.T, label string, raw json.RawMessage, text, wantHref string) {
	t.Helper()
	type treeMark struct {
		Type  string         `json:"type"`
		Attrs map[string]any `json:"attrs"`
	}
	type treeNode struct {
		Type    string     `json:"type"`
		Text    string     `json:"text"`
		Marks   []treeMark `json:"marks"`
		Content []treeNode `json:"content"`
	}
	var root treeNode
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatalf("%s: decode tree %s: %v", label, raw, err)
	}
	found := false
	var walk func(treeNode)
	walk = func(node treeNode) {
		if node.Type == "text" && node.Text == text {
			for _, mark := range node.Marks {
				if mark.Type == "link" && mark.Attrs["href"] == wantHref {
					found = true
				}
			}
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(root)
	if !found {
		t.Fatalf("%s has no text node %q carrying a link mark with href %q: %s", label, text, wantHref, raw)
	}
}

// TestUploadArtifactJSONKeepsALinkedImagesLink: an upload of a link around one whole image reads
// back from /text unchanged, and the document's markdown_tree draws the image with the link's
// address and title as its `link` and `linkTitle`. The control, a link around text and an image,
// reads back as the build before linked images reads it back, the image without the link; that
// text was captured by running this row there. That build reads the first upload back as
// `![x](i.png)`.
func TestUploadArtifactJSONKeepsALinkedImagesLink(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	for _, test := range []struct{ name, content, stored string }{
		{"linked-image.md", "[![x](i.png)](https://u.com \"t\")\n", "[![x](i.png)](https://u.com \"t\")\n"},
		{"linked-text-and-image.md", "[a ![x](i.png) b](https://u.com)\n", "[a ](https://u.com)![x](i.png)[ b](https://u.com)\n"},
	} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": test.name, "content": test.content,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %s: status=%d body=%s, want 201", test.name, response.Code, response.Body.String())
		}
		upload := decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, response)
		text := treesRequest(t, handler, "/api/v1/artifacts/"+upload.Artifact.ID+"/text", true)
		if text.Code != http.StatusOK {
			t.Fatalf("read %s: status=%d body=%s", test.name, text.Code, text.Body.String())
		}
		if got := decodeBody[struct {
			Markdown string `json:"markdown"`
		}](t, text).Markdown; got != test.stored {
			t.Errorf("%s: stored Markdown = %q, want %q", test.name, got, test.stored)
		}
		if test.name != "linked-image.md" {
			continue
		}
		tree, ok := valueAt(t, text, "markdown_tree")
		if !ok {
			t.Fatalf("GET /text with Dispatch-Trees: 1 carries no markdown_tree: %s", text.Body.String())
		}
		if !strings.Contains(string(tree), `"link":"https://u.com"`) || !strings.Contains(string(tree), `"linkTitle":"t"`) {
			t.Errorf("markdown_tree %s draws no image with link https://u.com and linkTitle t", tree)
		}
	}
}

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

func TestUploadRejectsMarkdownOutsideProofSchema(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": "<details>x</details>",
	}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_MARKDOWN"`) {
		t.Fatalf("invalid JSON Markdown: status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestUploadArtifactRejectsFileAndContent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": "# Inline\n",
	}, "architect-spec.md", "text/markdown", []byte("# File\n"), "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_INPUT"`) {
		t.Fatalf("file and content: status=%d body=%s", response.Code, response.Body.String())
	}
}
func TestUploadArtifactMultipartTrimsNameBeforeMIMEInference(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": " architect-spec.md ",
	}, "architect-spec.md", "", []byte("# Architect spec\n"), "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload whitespace-named document: status=%d body=%s", response.Code, response.Body.String())
	}
	upload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, response)
	if upload.Artifact.Name != "architect-spec.md" || upload.Artifact.Kind != "doc" || upload.Artifact.Primary {
		t.Fatalf("whitespace-named document = %#v, want non-primary Markdown document", upload.Artifact)
	}
}

// pngBytes is a PNG's eight-byte signature and then body: what http.DetectContentType reads as
// image/png, all an upload needs to be stored as a picture. Each call is a slice of its own.
func pngBytes(body string) []byte {
	return append([]byte("\x89PNG\r\n\x1a\n"), body...)
}

// An upload's kind is read from its bytes, never from the type its client declares, which any
// client sets at will. It is an image only when its bytes are one of the pictures a model is
// shown (PNG, JPEG, GIF, WebP), stored, kept in the file store and served under the type its
// bytes are; anything else, an SVG for one, is a file under the type its client declared. The
// rule is the same on an issue and in an agent's conversation.
func TestAnUploadIsAPictureOnlyWhenItsBytesAreOne(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	handler, _, _ := newTestServer(t, testServerOptions{files: memory})
	issue := fileIssue(t, handler)
	for _, owner := range []string{"/api/v1/issues/" + issue, "/api/v1/agents/" + agentSession} {
		for _, test := range []struct {
			name, declared string
			content        []byte
			kind, mime     string
		}{
			{"not-a-picture.png", "image/png", []byte("these bytes are text, whatever the type says"), "file", "image/png"},
			{"undeclared.png", "application/octet-stream", pngBytes("pixels"), "image", "image/png"},
			{"jpeg-declared-png.png", "image/png", []byte("\xff\xd8\xff\xe0\x00\x10JFIF"), "image", "image/jpeg"},
			{"animation.gif", "image/gif", []byte("GIF89a\x01\x00\x01\x00"), "image", "image/gif"},
			{"photo.webp", "application/octet-stream", []byte("RIFF\x24\x00\x00\x00WEBPVP8 frame"), "image", "image/webp"},
			{"drawing.svg", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "file", "image/svg+xml"},
		} {
			t.Run(owner+"/"+test.name, func(t *testing.T) {
				response := multipartRequest(t, handler, owner+"/artifacts", map[string]string{"name": test.name}, test.name, test.declared, test.content, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("upload: status=%d body=%s", response.Code, response.Body.String())
				}
				created := decodeBody[struct {
					Artifact model.Artifact `json:"artifact"`
					Version  model.Version  `json:"version"`
				}](t, response)
				if created.Artifact.Kind != test.kind || created.Version.MIME == nil || *created.Version.MIME != test.mime {
					t.Fatalf("declared %s: kind %q, version %+v; want kind %q stored as %s", test.declared, created.Artifact.Kind, created.Version, test.kind, test.mime)
				}
				if stored := memory.MIME(files.SHA256(test.content)); stored != test.mime {
					t.Errorf("the file store holds it as %q, want %s", stored, test.mime)
				}
				served := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+created.Artifact.ID+"/versions/1", nil, "alice")
				if served.Code != http.StatusOK || served.Header().Get("Content-Type") != test.mime || !bytes.Equal(served.Body.Bytes(), test.content) {
					t.Fatalf("download: status=%d Content-Type %q, want 200 %s with the bytes", served.Code, served.Header().Get("Content-Type"), test.mime)
				}
			})
		}
	}
}

func TestUploadArtifactJSONRejectsOversizedContent(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": strings.Repeat("x", maxArtifactBlobSize+1),
	}, "alice")
	if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"CAP_EXCEEDED"`) {
		t.Fatalf("oversized JSON content: status=%d body=%s", response.Code, response.Body.String())
	}
}

// A markdown document is bounded at 1 MiB, the bound an issue's spec and every edit already have
// (maxJSONRequestBytes), and three times the largest document ever stored; a binary artifact keeps
// 25 MiB (LEGION-465, D6).
func TestUploadRefusesAMarkdownDocumentOverOneMiB(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	over := []byte(strings.Repeat("word ", (maxDocumentMarkdownBytes/5)+1))
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "big.md"}, "big.md", "text/markdown", over, "alice")
	if response.Code != http.StatusRequestEntityTooLarge || !strings.Contains(response.Body.String(), `"code":"CAP_EXCEEDED"`) || !strings.Contains(response.Body.String(), "1 MiB") {
		t.Fatalf("markdown over 1 MiB: status=%d body=%s, want 413 CAP_EXCEEDED naming 1 MiB", response.Code, response.Body.String())
	}
	blob := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", over, "alice")
	if blob.Code != http.StatusCreated {
		t.Fatalf("binary of the same size: status=%d body=%s, want 201", blob.Code, blob.Body.String())
	}
}

// A multipart body the parser cannot read, such as one whose part header holds a control
// character, is the caller's malformed input: 400 with the parser's reason. Only a body past the
// upload's size limit is 413.
func TestUploadRefusesAMalformedMultipartBodyAsBadInput(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	send := func(contentType string, body []byte) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", bytes.NewReader(body))
		request.Header.Set("Content-Type", contentType)
		request.Header.Set("X-Dispatch-User", "alice")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	malformed := send("multipart/form-data; boundary=b", []byte("--b\r\n"+
		"Content-Disposition: form-data; name=\"file\"; filename=\"notes.md\"\r\n"+
		"Content-Type: text/markdown; x=\"a\x00b\"\r\n\r\n# Notes\r\n--b--\r\n"))
	if malformed.Code != http.StatusBadRequest || !strings.Contains(malformed.Body.String(), `"code":"ARTIFACT_INPUT"`) || !strings.Contains(malformed.Body.String(), `"error":"invalid multipart body: `) {
		t.Fatalf("part header holding a control character: status=%d body=%s, want 400 ARTIFACT_INPUT with the parser's reason", malformed.Code, malformed.Body.String())
	}
	over := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", make([]byte, maxArtifactBlobSize+(1<<20)+1), "alice")
	if over.Code != http.StatusRequestEntityTooLarge || !strings.Contains(over.Body.String(), `"code":"CAP_EXCEEDED"`) {
		t.Fatalf("body past the upload limit: status=%d body=%s, want 413 CAP_EXCEEDED", over.Code, over.Body.String())
	}
}

// The parser spools a file part past a megabyte to a temporary file. When the server cannot write
// that file, the failure is the server's, not the caller's: 500, logged, never a 400 that tells the
// caller its upload was malformed.
func TestAnUploadTheServerCannotSpoolIsItsOwnFailure(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv).
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	response := multipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{"name": "big.bin"}, "big.bin", "application/octet-stream", make([]byte, 2<<20), "alice")
	if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), `"code":"INTERNAL"`) {
		t.Fatalf("a part the server cannot spool: status=%d body=%s, want 500 INTERNAL", response.Code, response.Body.String())
	}
}

// The parser spools a file part past a megabyte to a temporary file, which net/http removes only
// for the request it handed its handler; the upload parses a copy the access log and the
// transaction tracking made, so through a real server every such upload left its file behind
// until the pod's ephemeral storage ran out and the kubelet evicted it. The upload removes the
// files itself, whether it stores the file or refuses the request after parsing it.
func TestAnUploadLeavesNoSpooledFileBehind(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv).
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	spool := t.TempDir()
	t.Setenv("TMPDIR", spool)
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	for _, row := range []struct {
		name   string
		fields map[string]string
		status int
	}{
		{name: "stored", fields: map[string]string{"name": "big.bin"}, status: http.StatusCreated},
		{name: "refused after parsing", fields: map[string]string{"name": "big.bin", "content": "inline"}, status: http.StatusBadRequest},
	} {
		t.Run(row.name, func(t *testing.T) {
			body, bodyType, err := apitest.MultipartUpload(row.fields, "big.bin", "application/octet-stream", make([]byte, 2<<20))
			if err != nil {
				t.Fatal(err)
			}
			request, err := http.NewRequest(http.MethodPost, server.URL+"/api/v1/issues/"+issue.Key+"/artifacts", body)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", bodyType)
			request.Header.Set("X-Dispatch-User", "alice")
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			answer, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode != row.status {
				t.Fatalf("status=%d body=%s, want %d", response.StatusCode, answer, row.status)
			}
			left, err := os.ReadDir(spool)
			if err != nil {
				t.Fatal(err)
			}
			if len(left) != 0 {
				names := make([]string, 0, len(left))
				for _, entry := range left {
					names = append(names, entry.Name())
				}
				t.Fatalf("the upload left %v in its temporary directory", names)
			}
		})
	}
}

func TestArtifactRoutesResolveUUIDsAndIssueScopedSlugs(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	otherIssueResponse := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Separate document record",
	}, "alice")
	if otherIssueResponse.Code != http.StatusCreated {
		t.Fatalf("create other issue: status=%d body=%s", otherIssueResponse.Code, otherIssueResponse.Body.String())
	}
	otherIssue := decodeBody[model.Issue](t, otherIssueResponse)

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "architect-spec.md", "content": "# Artifact routes\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create artifact: status=%d body=%s", created.Code, created.Body.String())
	}
	upload := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created)

	for _, route := range []struct {
		name   string
		method string
		suffix string
		body   any
	}{
		{name: "details", method: http.MethodGet},
		{name: "text", method: http.MethodGet, suffix: "/text"},
		{name: "version", method: http.MethodGet, suffix: "/versions/1"},
		{name: "named version", method: http.MethodPost, suffix: "/versions", body: map[string]string{"summary": "Named version"}},
		{name: "edit", method: http.MethodPost, suffix: "/edits", body: map[string]any{"ops": []any{}}},
	} {
		t.Run("invalid UUID "+route.name, func(t *testing.T) {
			response := dispatchRequest(t, handler, route.method, "/api/v1/artifacts/"+upload.Artifact.Slug+route.suffix, route.body, "alice")
			if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"`+notFoundCodeOf(route.suffix)+`"`) {
				t.Fatalf("invalid UUID %s: status=%d body=%s", route.name, response.Code, response.Body.String())
			}
		})
	}

	for _, route := range []struct {
		name   string
		suffix string
	}{
		{name: "details", suffix: ""},
		{name: "text", suffix: "/text"},
		{name: "version", suffix: "/versions/1"},
	} {
		t.Run(route.name, func(t *testing.T) {
			byID := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+upload.Artifact.ID+route.suffix, nil, "alice")
			bySlug := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts/"+upload.Artifact.Slug+route.suffix, nil, "alice")
			if byID.Code != http.StatusOK || bySlug.Code != http.StatusOK {
				t.Fatalf("read by ID=%d body=%s; by slug=%d body=%s", byID.Code, byID.Body.String(), bySlug.Code, bySlug.Body.String())
			}
			if byID.Body.String() != bySlug.Body.String() {
				t.Fatalf("read response by ID=%s, by slug=%s", byID.Body.String(), bySlug.Body.String())
			}
		})
	}

	for _, route := range []struct {
		name   string
		method string
		suffix string
		body   any
	}{
		{name: "named version", method: http.MethodPost, suffix: "/versions", body: map[string]string{"summary": "Named version"}},
		{name: "edit", method: http.MethodPost, suffix: "/edits", body: map[string]any{"ops": []any{}}},
	} {
		t.Run(route.name, func(t *testing.T) {
			for _, target := range []string{
				"/api/v1/artifacts/" + upload.Artifact.ID + route.suffix,
				"/api/v1/issues/" + issue.Key + "/artifacts/" + upload.Artifact.Slug + route.suffix,
			} {
				response := dispatchRequest(t, handler, route.method, target, route.body, "alice")
				if response.Code != http.StatusOK && response.Code != http.StatusCreated {
					t.Fatalf("%s %s: status=%d body=%s", route.method, target, response.Code, response.Body.String())
				}
			}
		})
	}

	for _, target := range []string{
		"/api/v1/issues/" + issue.Key + "/artifacts/missing",
		"/api/v1/issues/" + otherIssue.Key + "/artifacts/" + upload.Artifact.Slug,
	} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"ARTIFACT_NOT_FOUND"`) {
			t.Fatalf("missing scoped artifact %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
	}
}

func TestDocumentRoutesResolveUnambiguousFilenameAliases(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	projectDocument := createProjectDocument(t, handler, "TEST", "runbook.md", "# Runbook\n")

	for _, target := range []string{
		"/api/v1/issues/" + issue.Key + "/artifacts/spec.md",
		"/api/v1/projects/TEST/artifacts/" + projectDocument.Name,
	} {
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read document by filename %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
	}
}

func TestMissingIssueDocumentRouteListsItsSlugsAndNames(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "plan.md", "content": "# Plan\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create plan document: status=%d body=%s", created.Code, created.Body.String())
	}

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/artifacts/missing.md", nil, "alice")
	want := `document "missing.md" not found by slug; this issue's documents: spec (spec.md), plan-md (plan.md)`
	raw := response.Body.String()
	body := decodeBody[struct {
		Error string `json:"error"`
	}](t, response)
	if response.Code != http.StatusNotFound || !strings.Contains(raw, `"code":"ARTIFACT_NOT_FOUND"`) || body.Error != want {
		t.Fatalf("missing document route: status=%d body=%s, want 404 %q", response.Code, raw, want)
	}
}

// TestMissingDocumentOnABusyOwnerNamesTheClosestAndCountsTheRest holds the hint for an owner with
// more documents than it lists: the documents whose slug or filename is nearest the missing
// reference come first, the newest fill the rest, and the hint says how many the owner holds and
// which route lists them all.
func TestMissingDocumentOnABusyOwnerNamesTheClosestAndCountsTheRest(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	names := []string{"prediction-P1.md"}
	for index := range 10 {
		names = append(names, fmt.Sprintf("notes-%d.md", index))
	}
	for _, name := range names {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
			"name": name, "content": "# " + name + "\n",
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", name, created.Code, created.Body.String())
		}
	}
	for index := range 11 {
		createProjectDocument(t, handler, "TEST", fmt.Sprintf("runbook-%d.md", index), "# Runbook\n")
	}

	newest := func(prefix string, from, to int) string {
		var labels []string
		for index := from; index >= to; index-- {
			labels = append(labels, fmt.Sprintf("%s-%d-md (%s-%d.md)", prefix, index, prefix, index))
		}
		return strings.Join(labels, ", ")
	}
	for _, test := range []struct {
		target string
		want   string
	}{
		{
			target: "/api/v1/issues/" + issue.Key + "/artifacts/prediction-P1-md",
			want: `document "prediction-P1-md" not found by slug; this issue's 12 documents include: ` +
				"prediction-p1-md (prediction-P1.md), " + newest("notes", 9, 3) +
				"; GET /api/v1/issues/" + issue.Key + "/artifacts lists them all",
		},
		{
			target: "/api/v1/projects/TEST/artifacts/Runbook-2-md",
			want: `document "Runbook-2-md" not found by slug; this project's 11 documents include: ` +
				"runbook-2-md (runbook-2.md), " + newest("runbook", 9, 3) +
				"; GET /api/v1/projects/TEST/artifacts?unlinked=true lists them all",
		},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, test.target, nil, "alice")
		raw := response.Body.String()
		body := decodeBody[struct {
			Error string `json:"error"`
		}](t, response)
		if response.Code != http.StatusNotFound || body.Error != test.want {
			t.Fatalf("missing document %s: status=%d body=%s\nwant 404 %q", test.target, response.Code, raw, test.want)
		}
	}
}

// TestDocumentsNearestRanksByExactDistanceAndFoldsOnlyASCII holds the ranking envoy-client's
// documentsNearest repeats (its test of the same cases): a name holding the reference ranks by
// how much longer it is, so an old short match is not lost behind newer long ones, and only ASCII
// letters fold, so İ is not i in either ranker.
func TestDocumentsNearestRanksByExactDistanceAndFoldsOnlyASCII(t *testing.T) {
	t.Parallel()
	documents := func(names ...string) []model.Artifact {
		var out []model.Artifact
		for _, name := range names {
			out = append(out, model.Artifact{Slug: strings.ReplaceAll(name, ".", "-"), Name: name})
		}
		return out
	}
	for _, test := range []struct {
		reference string
		documents []model.Artifact
		want      []string
	}{
		{
			reference: "Plan",
			documents: documents("plan.md", "plan-alpha-archive.md", "plan-beta-archive.md", "plan-gamma-archive.md",
				"plan-delta-archive.md", "plan-omega-archive.md", "plan-kappa-archive.md", "plan-sigma-archive.md", "plan-theta-archive.md"),
			want: []string{"plan.md", "plan-beta-archive.md", "plan-theta-archive.md", "plan-sigma-archive.md", "plan-kappa-archive.md",
				"plan-omega-archive.md", "plan-delta-archive.md", "plan-gamma-archive.md", "plan-alpha-archive.md"},
		},
		{
			// Only the filename holds "plan.", and the slug is far: the slug's capped distance
			// must not tie the old match with the newer, longer ones.
			reference: "Plan.",
			documents: documents("plan.v1.md", "plan.alpha-archive.md", "plan.beta-archive.md", "plan.gamma-archive.md",
				"plan.delta-archive.md", "plan.omega-archive.md", "plan.kappa-archive.md", "plan.sigma-archive.md", "plan.theta-archive.md"),
			want: []string{"plan.v1.md", "plan.beta-archive.md", "plan.theta-archive.md", "plan.sigma-archive.md", "plan.kappa-archive.md",
				"plan.omega-archive.md", "plan.delta-archive.md", "plan.gamma-archive.md", "plan.alpha-archive.md"},
		},
		{
			reference: "İİİİ-md",
			documents: documents("iiii.md", "notes-0.md", "notes-1.md", "notes-2.md", "notes-3.md", "notes-4.md", "notes-5.md", "notes-6.md", "notes-7.md"),
			want:      []string{"notes-7.md", "notes-6.md", "notes-5.md", "notes-4.md", "notes-3.md", "notes-2.md", "notes-1.md", "notes-0.md", "iiii.md"},
		},
	} {
		var got []string
		for _, document := range documentsNearest(test.reference, test.documents) {
			got = append(got, document.Name)
		}
		if strings.Join(got, ",") != strings.Join(test.want, ",") {
			t.Errorf("documentsNearest(%q) = %v, want %v", test.reference, got, test.want)
		}
	}
}

func TestDocumentRoutesRejectAmbiguousFilenameWithSlugChoices(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createArtifactIssue(t, handler)
	issueDocument := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "duplicate.md", "content": "# Duplicate\n",
	}, "alice")
	if issueDocument.Code != http.StatusCreated {
		t.Fatalf("create issue document: status=%d body=%s", issueDocument.Code, issueDocument.Body.String())
	}
	projectDocument := createProjectDocument(t, handler, "TEST", "duplicate.md", "# Duplicate\n")
	creator := []byte(`{"kind":"user","id":"alice"}`)
	for _, issueKey := range []any{issue.Key, nil} {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, $3, $4, $5, false, $6)
		`, issueKey, "TEST", "duplicate-md-2", "duplicate.md", "doc", creator); err != nil {
			t.Fatalf("insert duplicate document: %v", err)
		}
	}

	for _, test := range []struct {
		name   string
		target string
		scope  string
	}{
		{name: "issue", target: "/api/v1/issues/" + issue.Key + "/artifacts/duplicate.md", scope: "issue"},
		{name: "project", target: "/api/v1/projects/TEST/artifacts/" + projectDocument.Name, scope: "project"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := dispatchRequest(t, handler, http.MethodGet, test.target, nil, "alice")
			raw := response.Body.String()
			body := decodeBody[struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}](t, response)
			want := `"duplicate.md" names 2 documents on this ` + test.scope + "; use a slug: duplicate-md (duplicate.md), duplicate-md-2 (duplicate.md)"
			if response.Code != http.StatusBadRequest || body.Code != "ARTIFACT_REFERENCE_AMBIGUOUS" || body.Error != want {
				t.Fatalf("ambiguous document route: status=%d body=%s, want 400 ARTIFACT_REFERENCE_AMBIGUOUS %q", response.Code, raw, want)
			}
		})
	}
}

// An upload whose name is an existing artifact's slug on the same owner is that artifact's next
// version, for an issue's, a project's and an agent's conversation's uploads alike. Minting a
// second artifact there (`plan-md-2`, named `plan-md`) would leave `plan-md` naming two documents,
// one by its slug and one by its name, and a document an upload made holds a version, which no
// route removes (removeArtifact takes only an untouched document), so the two would stand for good.
func TestAnUploadNamedAfterAnArtifactsSlugIsItsNextVersion(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createArtifactIssue(t, handler)
	type answer struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}
	upload := func(path string, body map[string]any) answer {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, path, body, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %q to %s: status=%d body=%s", body["name"], path, response.Code, response.Body.String())
		}
		return decodeBody[answer](t, response)
	}
	uploadImage := func(path, name string, content []byte) answer {
		t.Helper()
		response := multipartRequest(t, handler, path, map[string]string{"name": name}, name, "image/png", content, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("upload %q to %s: status=%d body=%s", name, path, response.Code, response.Body.String())
		}
		return decodeBody[answer](t, response)
	}
	sessionPath := "/api/v1/agents/" + agentSession + "/artifacts"
	for _, test := range []struct {
		name   string
		owner  string
		create func() answer
		again  func() answer
	}{
		{
			name:  "issue",
			owner: issue.Key,
			create: func() answer {
				return upload("/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n"})
			},
			again: func() answer {
				return upload("/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{"name": "plan-md", "content": "# Plan, again\n", "precondition": uploadBaseNamed(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", "plan-md")})
			},
		},
		{
			name:  "project",
			owner: "TEST",
			create: func() answer {
				return upload("/api/v1/projects/TEST/artifacts", map[string]any{"name": "plan.md", "content": "# Plan\n"})
			},
			again: func() answer {
				return upload("/api/v1/projects/TEST/artifacts", map[string]any{"name": "plan-md", "content": "# Plan, again\n", "precondition": uploadBaseNamed(t, handler, "/api/v1/projects/TEST/artifacts", "plan-md")})
			},
		},
		{
			name:   "agent conversation",
			owner:  "agent/" + agentSession,
			create: func() answer { return uploadImage(sessionPath, "shot.png", pngBytes("first")) },
			again:  func() answer { return uploadImage(sessionPath, "shot-png", pngBytes("second")) },
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			first := test.create()
			second := test.again()
			if second.Artifact.ID != first.Artifact.ID || second.Artifact.Slug != first.Artifact.Slug || second.Version.Number != 2 {
				t.Fatalf("upload under slug %q = artifact %s (%s, %q) version %d; want %s's version 2",
					first.Artifact.Slug, second.Artifact.ID, second.Artifact.Slug, second.Artifact.Name, second.Version.Number, first.Artifact.ID)
			}
			// Every reference this test made, a slug or a name, names one artifact on the owner.
			for _, reference := range []string{first.Artifact.Slug, first.Artifact.Name} {
				var count int
				if err := database.Pool.QueryRow(context.Background(), `
					select count(*) from artifacts
					where coalesce(issue_key, project_key, 'agent/' || session_id) = $1 and $2 in (slug, name)
				`, test.owner, reference).Scan(&count); err != nil {
					t.Fatalf("count artifacts: %v", err)
				}
				if count != 1 {
					t.Fatalf("%q names %d artifacts on %s, want 1", reference, count, test.owner)
				}
			}
		})
	}
}

// An upload under an artifact's slug whose content is of another kind cannot be that artifact's
// version, and is refused naming the artifact, rather than stored as a second artifact the slug
// would also name.
func TestAnUploadNamedAfterAnArtifactsSlugOfAnotherKindIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createArtifactIssue(t, handler)
	path := "/api/v1/issues/" + issue.Key + "/artifacts"
	if created := dispatchRequest(t, handler, http.MethodPost, path, map[string]string{"name": "report.md", "content": "# Report\n"}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create report.md: status=%d body=%s", created.Code, created.Body.String())
	}
	response := multipartRequest(t, handler, path, map[string]string{"name": "report-md"}, "report-md", "application/octet-stream", []byte("report"), "alice")
	body := decodeBody[struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}](t, response)
	want := `"report-md" names artifact report-md (report.md), whose kind is doc; this upload's kind is file, so it cannot be its next version: give it another name`
	if response.Code != http.StatusBadRequest || body.Code != "ARTIFACT_KIND_MISMATCH" || body.Error != want {
		t.Fatalf("upload under a doc's slug as a file: status=%d body=%s, want 400 ARTIFACT_KIND_MISMATCH %q", response.Code, response.Body.String(), want)
	}
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifacts where issue_key = $1 and slug like 'report-md%'`, issue.Key).Scan(&count); err != nil {
		t.Fatalf("count artifacts: %v", err)
	}
	if count != 1 {
		t.Fatalf("issue holds %d report-md artifacts, want 1", count)
	}
}

// An upload refused for its name, its kind or its owner writes no object to the file store: the
// object is written before the upload's transaction opens, and an object no version names is one
// nothing ever deletes.
func TestARefusedFileUploadLeavesNoObjectInTheFileStore(t *testing.T) {
	t.Parallel()
	issueUploads := func(issue model.Issue) string { return "/api/v1/issues/" + issue.Key + "/artifacts" }
	for _, test := range []struct {
		name    string
		before  func(t *testing.T, handler http.Handler, issue model.Issue)
		path    func(issue model.Issue) string
		upload  string
		content []byte
		mime    string
		status  int
		code    string
		objects int
	}{
		{
			name: "a file under a document's slug",
			before: func(t *testing.T, handler http.Handler, issue model.Issue) {
				if response := dispatchRequest(t, handler, http.MethodPost, issueUploads(issue), map[string]string{"name": "report.md", "content": "# Report\n"}, "alice"); response.Code != http.StatusCreated {
					t.Fatalf("create report.md: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			path:   issueUploads,
			upload: "report-md", content: []byte("report"), mime: "application/octet-stream",
			status: http.StatusBadRequest, code: "ARTIFACT_KIND_MISMATCH",
		},
		{
			name: "a file under an image's name",
			before: func(t *testing.T, handler http.Handler, issue model.Issue) {
				if response := multipartRequest(t, handler, issueUploads(issue), map[string]string{"name": "shot.png"}, "shot.png", "image/png", pngBytes("first"), "alice"); response.Code != http.StatusCreated {
					t.Fatalf("upload shot.png: status=%d body=%s", response.Code, response.Body.String())
				}
			},
			path:   issueUploads,
			upload: "shot.png", content: []byte("not a picture"), mime: "application/octet-stream",
			status: http.StatusBadRequest, code: "ARTIFACT_KIND_MISMATCH", objects: 1,
		},
		{
			name:   "a new name past its bound",
			path:   issueUploads,
			upload: strings.Repeat("n", maxNewArtifactKeyBytes+1), content: pngBytes("long"), mime: "image/png",
			status: http.StatusBadRequest, code: "INVALID_ARTIFACT",
		},
		{
			name:   "a new reference key past its bound",
			path:   issueUploads,
			upload: strings.Repeat("k", maxNewArtifactKeyBytes), content: pngBytes("key"), mime: "image/png",
			status: http.StatusBadRequest, code: "INVALID_ARTIFACT",
		},
		{
			name:   "a project that does not exist",
			path:   func(model.Issue) string { return "/api/v1/projects/NOPE/artifacts" },
			upload: "shot.png", content: pngBytes("nowhere"), mime: "image/png",
			status: http.StatusNotFound,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := filestest.NewMemory()
			handler, _, _ := newTestServer(t, testServerOptions{files: files})
			issue := createArtifactIssue(t, handler)
			if test.before != nil {
				test.before(t, handler, issue)
			}
			response := multipartRequest(t, handler, test.path(issue), map[string]string{"name": test.upload}, "upload", test.mime, test.content, "alice")
			if response.Code != test.status || !strings.Contains(response.Body.String(), `"code":"`+test.code) {
				t.Fatalf("refused upload: status=%d body=%s, want %d %s", response.Code, response.Body.String(), test.status, test.code)
			}
			if got := files.Len(); got != test.objects {
				t.Fatalf("the file store holds %d objects after a refused upload, want %d", got, test.objects)
			}
		})
	}
}

// Uploads at once to one owner that holds no plan yet, some named `plan.md` and the rest `plan-md`,
// are all stored, and leave no reference, a name or a slug, that names two artifacts. Which name
// lands first decides whether they make one artifact or two: `plan-md` first holds that name and
// slug, and `plan.md` then gets `plan-md-2`. Neither upload may look its artifact up while the
// other is still creating one, which a project's upload, with no row to lock as an issue's has,
// needs its own lock for. Only the first upload of each name creates: one that reaches an owner
// already holding the name is a replacement, which names no token here and is taken unchecked
// (INFRA-4980).
func TestConcurrentUploadsUnderOneNameAndItsSlugLeaveNoReferenceNamingTwo(t *testing.T) {
	t.Parallel()
	for _, owner := range []string{"issue", "project"} {
		t.Run(owner, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{})
			issue := createArtifactIssue(t, handler)
			path, ownerKey := "/api/v1/projects/TEST/artifacts", "TEST"
			if owner == "issue" {
				path, ownerKey = "/api/v1/issues/"+issue.Key+"/artifacts", issue.Key
			}
			const uploads = 6
			start := make(chan struct{})
			responses := make(chan *httptest.ResponseRecorder, uploads)
			for index := range uploads {
				name := []string{"plan.md", "plan-md"}[index%2]
				go func() {
					<-start
					responses <- dispatchRequest(t, handler, http.MethodPost, path, map[string]string{
						"name": name, "content": "# Plan " + string(rune('a'+index)) + "\n",
					}, "alice")
				}()
			}
			close(start)
			for range uploads {
				response := awaitResponse(t, responses)
				if response.Code != http.StatusCreated {
					t.Fatalf("concurrent upload: status=%d body=%s, want 201", response.Code, response.Body.String())
				}
			}

			rows, err := database.Pool.Query(context.Background(), `
				select a.slug || ' (' || a.name || ') and ' || b.slug || ' (' || b.name || ')'
				from artifacts a join artifacts b
					on coalesce(a.issue_key, a.project_key) = coalesce(b.issue_key, b.project_key) and a.id < b.id
				where coalesce(a.issue_key, a.project_key) = $1 and (a.name in (b.name, b.slug) or a.slug in (b.name, b.slug))
			`, ownerKey)
			if err != nil {
				t.Fatalf("read artifacts sharing a reference: %v", err)
			}
			shared, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatalf("read artifacts sharing a reference: %v", err)
			}
			if len(shared) != 0 {
				t.Fatalf("artifacts sharing a reference on %s: %v, want none", ownerKey, shared)
			}
		})
	}
}

// unrecordedPeople is a people store for a test with no database: it records nobody.
type unrecordedPeople struct{ auth.PeopleStore }

func (unrecordedPeople) Record(context.Context, string) error { return nil }

func TestArtifactIDRoutesValidateBeforeDatabaseUse(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	Register(mux, t.Context(), Deps{
		Store:    &store.Store{},
		Identity: identity.HeaderIdentity{People: unrecordedPeople{}},
	})

	for _, route := range []struct {
		name   string
		method string
		suffix string
		body   any
	}{
		{name: "details", method: http.MethodGet},
		{name: "text", method: http.MethodGet, suffix: "/text"},
		{name: "version", method: http.MethodGet, suffix: "/versions/1"},
		{name: "named version", method: http.MethodPost, suffix: "/versions", body: map[string]string{"summary": "Named version"}},
		{name: "edit", method: http.MethodPost, suffix: "/edits", body: map[string]any{"ops": []any{}}},
	} {
		t.Run(route.name, func(t *testing.T) {
			response := dispatchRequest(t, mux, route.method, "/api/v1/artifacts/not-a-uuid"+route.suffix, route.body, "alice")
			if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), `"code":"`+notFoundCodeOf(route.suffix)+`"`) {
				t.Fatalf("invalid UUID %s: status=%d body=%s", route.name, response.Code, response.Body.String())
			}
		})
	}
}

// notFoundCodeOf is the code a route under /api/v1/artifacts/{id} answers an id that names no
// document with: ARTIFACT_TEXT_NOT_FOUND from the text read, whose ARTIFACT_NOT_FOUND a page of
// legion-envoy-v36.7.0 reads as an order to delete its saved typing (getArtifactText), and
// ARTIFACT_NOT_FOUND from every other.
func notFoundCodeOf(suffix string) string {
	if suffix == "/text" {
		return "ARTIFACT_TEXT_NOT_FOUND"
	}
	return "ARTIFACT_NOT_FOUND"
}

// sentUpload is what a test upload's sender reads back: its answer, and whether the server read
// its body to the end, as drainBeforeAnswer reads one before an early answer.
type sentUpload struct {
	*httptest.ResponseRecorder
	readWhole bool
}

// sendBigUpload posts a 4 MiB file to the issue as alice, under key when key is not empty, in a
// multipart body of its own - a boundary of its own, as every attempt of a client's has.
func sendBigUpload(t *testing.T, handler http.Handler, issueKey, key string) sentUpload {
	t.Helper()
	return sendUpload(t, handler, issueKey, key, bytes.Repeat([]byte("a"), 4<<20))
}

// sendUpload posts file to the issue as big.bin, as sendBigUpload posts its 4 MiB.
func sendUpload(t *testing.T, handler http.Handler, issueKey, key string, file []byte) sentUpload {
	t.Helper()
	return sendNamedUpload(t, handler, "/api/v1/issues/"+issueKey+"/artifacts", key, "big.bin", "application/octet-stream", file)
}

func sendNamedUpload(t *testing.T, handler http.Handler, path, key, name, contentType string, file []byte) sentUpload {
	t.Helper()
	body, bodyType, err := apitest.MultipartUpload(map[string]string{"name": name}, name, contentType, file)
	if err != nil {
		t.Fatal(err)
	}
	size := int64(body.Len())
	sent := &countingBody{Reader: body}
	request := httptest.NewRequest(http.MethodPost, path, sent)
	request.Header.Set("Content-Type", bodyType)
	request.Header.Set("X-Dispatch-User", "alice")
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return sentUpload{ResponseRecorder: response, readWhole: sent.read.Load() == size}
}

// unspooled runs send with the temporary directory gone, where a request that spooled a body past
// a megabyte - the keyed layer's spool, the multipart parser's - is answered 500
// (TestAnUploadTheServerCannotSpoolIsItsOwnFailure), and puts it back once send has answered:
// TestARepeatOfAnUploadStillRunningWaitsForItsAnswerAfterTheIssueCloses sends a second keyed
// upload of four megabytes after this one, which spools in its turn and would be answered 500
// rather than the replay it asserts. Go's own restore, which t.Setenv registers, comes too late
// for that, since it runs when the test ends; the absent case goes through fixtureenv.Unset
// rather than a bare os.Unsetenv, which docs/testing.md refuses.
func unspooled(t *testing.T, send func()) {
	t.Helper()
	previous, had := os.LookupEnv("TMPDIR")
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	send()
	if had {
		t.Setenv("TMPDIR", previous)
		return
	}
	fixtureenv.Unset(t, "TMPDIR")
}

// closeArtifactIssue closes the issue as alice.
func closeArtifactIssue(t *testing.T, handler http.Handler, issueKey string) {
	t.Helper()
	if closing := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issueKey,
		map[string]string{"status": "done"}, "alice"); closing.Code != http.StatusOK {
		t.Fatalf("close the issue: status=%d body=%s", closing.Code, closing.Body.String())
	}
}

// issueArtifactCount counts the issue's artifacts.
func issueArtifactCount(t *testing.T, database *store.Store, issueKey string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from artifacts where issue_key = $1`, issueKey).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

// INFRA-258. An upload to a closed issue is refused 409 ISSUE_CLOSED before any of
// its body is spooled, keyed or not: the keyed layer spools a body whole before its handler runs,
// and the multipart parser spools one whole before the handler reaches its issue, so a closed
// issue's 20 MB upload was written out in full only to be refused. The body is read off the
// connection and discarded before the refusal (drainBeforeAnswer). Nothing is stored and no key is
// claimed.
func TestAnUploadToAClosedIssueIsRefusedBeforeItsBodyIsSpooled(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv in
	// unspooled).
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createArtifactIssue(t, handler)
	closeArtifactIssue(t, handler, issue.Key)
	before := issueArtifactCount(t, database, issue.Key)
	for name, key := range map[string]string{"an unkeyed upload": "", "a keyed upload": "closed-upload"} {
		unspooled(t, func() {
			response := sendBigUpload(t, handler, issue.Key, key)
			if code, _ := refusalOf(t, response.ResponseRecorder); response.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
				t.Errorf("%s to a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED, unspooled", name, response.Code, response.Body.String())
			}
			if !response.readWhole {
				t.Errorf("%s to a closed issue was refused before its body was read to the end", name)
			}
		})
	}
	if after, keys := issueArtifactCount(t, database, issue.Key), countRequestKeys(t, database); after != before || keys != 0 {
		t.Fatalf("the refused uploads left %d artifacts (was %d) and %d keys, want nothing written", after, before, keys)
	}
}

// INFRA-258. A repeat of an upload that landed is answered what that upload was,
// whatever its issue's state now. Its answer was lost - a dropped connection, a reload that resumed
// the write - and the issue closed before the repeat, as Legion's merge closes one: the upload is
// stored, so the closed-issue refusal must not answer it. The key holds the answer, and the keyed
// layer replays it; the file is stored once.
func TestARepeatOfAnUploadThatLandedReplaysItsAnswerAfterTheIssueCloses(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
	issue := createArtifactIssue(t, handler)
	before := issueArtifactCount(t, database, issue.Key)
	landed := sendBigUpload(t, handler, issue.Key, "landed-upload")
	if landed.Code != http.StatusCreated {
		t.Fatalf("the first upload: status=%d body=%s", landed.Code, landed.Body.String())
	}
	// The test drops nothing but its own reading of the answer: the client never saw it.
	closeArtifactIssue(t, handler, issue.Key)
	repeat := sendBigUpload(t, handler, issue.Key, "landed-upload")
	if repeat.Code != http.StatusCreated || !replayed(repeat.ResponseRecorder) || repeat.Body.String() != landed.Body.String() {
		t.Fatalf("the repeat once the issue closed: status=%d replayed=%v body=%s, want the first upload's 201 replayed",
			repeat.Code, replayed(repeat.ResponseRecorder), repeat.Body.String())
	}
	if count := issueArtifactCount(t, database, issue.Key); count != before+1 {
		t.Fatalf("the issue holds %d artifacts (%d before the upload), want the one upload added", count, before)
	}
}

func TestARepeatOfAStoredUploadWhoseAnswerWasLostIsAnsweredWithItsVersion(t *testing.T) {
	t.Parallel()
	memory := filestest.NewMemory()
	handler, database, _ := newTestServer(t, testServerOptions{files: memory})
	issue := createArtifactIssue(t, handler)
	issuePath := "/issues/" + issue.Key + "/artifacts"
	projectPath := "/projects/TEST/artifacts"
	agentPath := "/agents/" + agentSession + "/artifacts"
	image := pngBytes("first upload")
	for _, row := range []struct {
		name, api, path, filename, mime string
		content                         []byte
	}{
		{"v1 issue PNG", "/api/v1", issuePath, "v1.png", "image/png", image},
		{"v1 project PNG", "/api/v1", projectPath, "v1.png", "image/png", image},
		{"v1 agent PNG", "/api/v1", agentPath, "v1.png", "image/png", image},
		{"v2 issue PNG", "/api/v2", issuePath, "v2.png", "image/png", image},
		{"v2 project PNG", "/api/v2", projectPath, "v2.png", "image/png", image},
		{"v2 agent PNG", "/api/v2", agentPath, "v2.png", "image/png", image},
		{"v1 issue PDF", "/api/v1", issuePath, "report.pdf", "application/pdf", []byte("%PDF-1.7\n")},
		{"v1 issue Markdown", "/api/v1", issuePath, "report.md", "text/markdown", []byte("# Report\n")},
	} {
		t.Run(row.name, func(t *testing.T) {
			key := strings.ReplaceAll(row.name, " ", "-")
			path := row.api + row.path
			first := sendNamedUpload(t, handler, path, key, row.filename, row.mime, row.content)
			if first.Code != http.StatusCreated {
				t.Fatalf("the first upload: status=%d body=%s", first.Code, first.Body.String())
			}
			landed := decodeBody[artifactUploadResponse](t, first.ResponseRecorder)
			if landed.Artifact.ID == "" || landed.Artifact.Slug == "" || landed.Version.Number != 1 {
				t.Fatalf("the first upload: artifact id=%q slug=%q version=%d, want a new artifact at version 1",
					landed.Artifact.ID, landed.Artifact.Slug, landed.Version.Number)
			}
			if tag, err := database.Pool.Exec(t.Context(), `
				update request_keys set `+unansweredUploadKey+`, leased_at = null
				where idempotency_key = $1 and committed_at is not null
			`, key); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("rewrite the committed key's row: rows=%d err=%v", tag.RowsAffected(), err)
			}

			t.Run("lost answer", func(t *testing.T) {
				repeat := sendNamedUpload(t, handler, path, key, row.filename, row.mime, row.content)
				requireReplayedUpload(t, landed, repeat)
			})
			t.Run("different body", func(t *testing.T) {
				other := pngBytes("different upload")
				repeat := sendNamedUpload(t, handler, path, key, row.filename, "image/png", other)
				if code, _ := refusalOf(t, repeat.ResponseRecorder); repeat.Code != http.StatusUnprocessableEntity || code != contracts.IdempotencyKeyReused {
					t.Fatalf("another file under the same key: status=%d body=%s, want 422 %s",
						repeat.Code, repeat.Body.String(), contracts.IdempotencyKeyReused)
				}
				if memory.MIME(files.SHA256(other)) != "" {
					t.Fatal("the file store holds the refused upload")
				}
			})

			if versions := documentVersions(t, handler, landed.Artifact.ID); len(versions) != 1 || versions[0].Number != landed.Version.Number {
				t.Fatalf("stored versions = %+v, want only version %d", versions, landed.Version.Number)
			}
			download := fmt.Sprintf("/api/v1%s/%s/versions/%d?download=true", row.path, landed.Artifact.Slug, landed.Version.Number)
			read := dispatchRequest(t, handler, http.MethodGet, download, nil, "alice")
			if read.Code != http.StatusOK || !bytes.Equal(read.Body.Bytes(), row.content) {
				t.Fatalf("read %s: status=%d body=%q, want 200 with the first upload's bytes %q", download, read.Code, read.Body.Bytes(), row.content)
			}
		})
	}
}

const unansweredUploadKey = `status = null, headers = null, response = null`

func requireReplayedUpload(t *testing.T, landed artifactUploadResponse, repeat sentUpload) {
	t.Helper()
	if repeat.Code != http.StatusCreated || !replayed(repeat.ResponseRecorder) || !repeat.readWhole {
		t.Fatalf("the repeat: status=%d replayed=%v read whole=%v body=%s, want 201 replayed with its body read to the end",
			repeat.Code, replayed(repeat.ResponseRecorder), repeat.readWhole, repeat.Body.String())
	}
	got := decodeBody[artifactUploadResponse](t, repeat.ResponseRecorder)
	if got.Artifact.ID != landed.Artifact.ID || got.Artifact.Slug != landed.Artifact.Slug || got.Version.Number != landed.Version.Number {
		t.Fatalf("the repeat: artifact id=%q slug=%q version=%d, want id=%q slug=%q version=%d",
			got.Artifact.ID, got.Artifact.Slug, got.Version.Number, landed.Artifact.ID, landed.Artifact.Slug, landed.Version.Number)
	}
}

// heldFileStore is a file store whose Put says it was reached and then waits for release. An upload
// held there has claimed its key, and has not yet begun the transaction that locks its issue, so the
// issue can close while the upload is in flight.
type heldFileStore struct {
	*filestest.Memory
	reached chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (s *heldFileStore) Put(ctx context.Context, sha, mime string, body []byte) error {
	s.once.Do(func() { close(s.reached) })
	<-s.release
	return s.Memory.Put(ctx, sha, mime, body)
}

// INFRA-258. A repeat of an upload whose first request is still running when its
// issue closes is told 409 KEY_IN_FLIGHT, unspooled, and not ISSUE_CLOSED: the first request
// decides, under the issue's lock, whether the upload lands, and once it has answered the repeat is
// given that answer. Here the first request reaches the issue after the close, so its answer, and
// the repeat's, is its own 409 ISSUE_CLOSED.
func TestARepeatOfAnUploadStillRunningWaitsForItsAnswerAfterTheIssueCloses(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv in
	// unspooled).
	held := &heldFileStore{Memory: filestest.NewMemory(), reached: make(chan struct{})}
	handler, database, _ := newTestServer(t, testServerOptions{files: held})
	release, releaseOnce := heldUntilReleased(t)
	held.release = release
	issue := createArtifactIssue(t, handler)
	before := issueArtifactCount(t, database, issue.Key)
	answered := make(chan sentUpload, 1)
	go func() { answered <- sendBigUpload(t, handler, issue.Key, "running-upload") }()
	testwait.Receive(t, "the first upload to reach the file store", held.reached)
	closeArtifactIssue(t, handler, issue.Key)

	// The first upload has parsed its spooled body already: it reaches nothing more of the
	// temporary directory.
	unspooled(t, func() {
		repeat := sendBigUpload(t, handler, issue.Key, "running-upload")
		if code, _ := refusalOf(t, repeat.ResponseRecorder); repeat.Code != http.StatusConflict || code != contracts.IdempotencyKeyInFlight ||
			repeat.Header().Get("Retry-After") != "1" || !repeat.readWhole {
			t.Fatalf("a repeat while the first upload runs on a closed issue: status=%d body=%s read whole=%v, want 409 %s with Retry-After: 1, unspooled, its body read to the end",
				repeat.Code, repeat.Body.String(), repeat.readWhole, contracts.IdempotencyKeyInFlight)
		}
	})

	releaseOnce()
	first := testwait.Receive(t, "the first upload's answer once released", answered)
	if code, _ := refusalOf(t, first.ResponseRecorder); first.Code != http.StatusConflict || code != "ISSUE_CLOSED" {
		t.Fatalf("the first upload, which reached its issue after the close: status=%d body=%s, want 409 ISSUE_CLOSED",
			first.Code, first.Body.String())
	}
	after := sendBigUpload(t, handler, issue.Key, "running-upload")
	if after.Code != first.Code || !replayed(after.ResponseRecorder) || after.Body.String() != first.Body.String() {
		t.Fatalf("a repeat once the first upload answered: status=%d replayed=%v body=%s, want its answer %s replayed",
			after.Code, replayed(after.ResponseRecorder), after.Body.String(), first.Body.String())
	}
	if count := issueArtifactCount(t, database, issue.Key); count != before {
		t.Fatalf("the issue holds %d artifacts (%d before the upload), want none added", count, before)
	}
}

// INFRA-258. The closed-issue refusal runs before the body is spooled only where
// the upload's handler would run: a key no row holds
// (TestAnUploadToAClosedIssueIsRefusedBeforeItsBodyIsSpooled), one past its window, and one whose
// holder died with nothing committed, which the next attempt takes over. Every key the keyed layer
// answers itself is answered by it, whatever the issue's state: a first request that committed its
// upload and is still running is KEY_IN_FLIGHT, unspooled; if it died before its answer was
// kept, the layer replays the stored version once it has read the repeat's digest. Each case
// lands an upload, closes the issue, and rewrites the key's row into the state it names.
func TestAClosedIssueRefusesAnUploadOnlyWhereItsHandlerWouldRun(t *testing.T) {
	// Not parallel: it sets the environment variable TMPDIR of the whole process (t.Setenv in
	// unspooled).
	for _, state := range []struct {
		name      string
		set       string
		args      []any
		code      string
		unspooled bool
	}{
		{name: "in flight, its upload committed", set: unansweredUploadKey + `, leased_at = now()`, code: contracts.IdempotencyKeyInFlight, unspooled: true},
		{name: "lapsed after committing its upload", set: unansweredUploadKey + `, leased_at = null`},
		{name: "abandoned with nothing committed", set: unansweredUploadKey + `, leased_at = null, committed_at = null, recovery = null`, code: "ISSUE_CLOSED", unspooled: true},
		{
			name: "past its window", set: `created_at = now() - make_interval(secs => $1) - interval '1 minute'`,
			args: []any{contracts.IdempotencyKeyTTL.Seconds()}, code: "ISSUE_CLOSED", unspooled: true,
		},
	} {
		t.Run(state.name, func(t *testing.T) {
			handler, database, _ := newTestServer(t, testServerOptions{files: filestest.NewMemory()})
			issue := createArtifactIssue(t, handler)
			landed := sendBigUpload(t, handler, issue.Key, "an-upload")
			if landed.Code != http.StatusCreated {
				t.Fatalf("the first upload: status=%d body=%s", landed.Code, landed.Body.String())
			}
			closeArtifactIssue(t, handler, issue.Key)
			// The test's only key is the upload's.
			if tag, err := database.Pool.Exec(context.Background(), `update request_keys set `+state.set, state.args...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("rewrite the key's row: rows=%d err=%v", tag.RowsAffected(), err)
			}
			send := func() {
				repeat := sendBigUpload(t, handler, issue.Key, "an-upload")
				if state.code == "" {
					requireReplayedUpload(t, decodeBody[artifactUploadResponse](t, landed.ResponseRecorder), repeat)
					return
				}
				if code, _ := refusalOf(t, repeat.ResponseRecorder); repeat.Code != http.StatusConflict || code != state.code || !repeat.readWhole {
					t.Fatalf("the repeat: status=%d body=%s read whole=%v, want 409 %s, its body read to the end",
						repeat.Code, repeat.Body.String(), repeat.readWhole, state.code)
				}
			}
			if state.unspooled {
				unspooled(t, send)
			} else {
				send()
			}
		})
	}
}
