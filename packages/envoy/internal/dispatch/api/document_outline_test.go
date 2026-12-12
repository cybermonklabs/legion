package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// outlineMarkdown holds a top-level heading of each level the outline lists, beside a "## " line in
// a fenced block and a heading in a list item, which are no top-level heading.
const outlineMarkdown = "# Title\n\n## Summary\n\nIt judges.\n\n```md\n## Not a heading\n```\n\n" +
	"- ## In a list\n\nSetext\n------\n\n### Deep\n\nDone.\n"

// outlineAnswer is what a text read answers of a document's markdown and its outline.
type outlineAnswer struct {
	Markdown string            `json:"markdown"`
	Outline  *[]outlineHeading `json:"outline"`
}

// TestTheTextReadsCarryTheOutlineOfTheMarkdownTheyAnswer: a text read that asks for the outline,
// ?outline=true at /api/v1 and include=outline at /api/v2, carries each top-level heading of the
// markdown it answers, read by the editor's parser, with ranges into that markdown; a heading in a
// fenced block or a list is not listed, and a read that does not ask carries no outline member.
func TestTheTextReadsCarryTheOutlineOfTheMarkdownTheyAnswer(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "outline.md", "content": outlineMarkdown,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact

	want := []struct {
		level int
		words string
	}{{1, "Title"}, {2, "Summary"}, {2, "Setext"}, {3, "Deep"}}
	for _, path := range []string{
		"/api/v1/artifacts/" + artifact.ID + "/text?outline=true",
		"/api/v1/issues/" + issue.Key + "/artifacts/" + artifact.Slug + "/text?outline=true",
		"/api/v2/artifacts/" + artifact.ID + "?include=outline",
		"/api/v2/issues/" + issue.Key + "/artifacts?include=outline&slug=" + artifact.Slug,
	} {
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		var answer outlineAnswer
		if strings.Contains(path, "slug=") {
			listed := decodeBody[struct {
				Items []outlineAnswer `json:"items"`
			}](t, response)
			if len(listed.Items) != 1 {
				t.Fatalf("GET %s lists %d documents, want the one its slug names", path, len(listed.Items))
			}
			answer = listed.Items[0]
		} else {
			answer = decodeBody[outlineAnswer](t, response)
		}
		if answer.Outline == nil || len(*answer.Outline) != len(want) {
			t.Fatalf("GET %s carries the outline %+v of\n%s\nwant %d headings", path, answer.Outline, answer.Markdown, len(want))
		}
		for index, heading := range *answer.Outline {
			if heading.Level != want[index].level || heading.Words != want[index].words {
				t.Errorf("GET %s: heading %d = %+v, want level %d %q", path, index, heading, want[index].level, want[index].words)
			}
			if heading.From < 0 || heading.To > len(answer.Markdown) || heading.To < heading.From ||
				!strings.Contains(answer.Markdown[heading.From:heading.To], heading.Words) {
				t.Errorf("GET %s: heading %+v does not index its words in the markdown it came with:\n%s", path, heading, answer.Markdown)
			}
		}
		if !slices.IsSortedFunc(*answer.Outline, func(a, b outlineHeading) int { return a.From - b.From }) {
			t.Errorf("GET %s: the outline %+v is not in document order", path, *answer.Outline)
		}
	}

	for _, path := range []string{
		"/api/v1/artifacts/" + artifact.ID + "/text",
		"/api/v1/artifacts/" + artifact.ID + "/text?outline=1",
		"/api/v2/artifacts/" + artifact.ID + "?include=text",
	} {
		response := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"outline"`) {
			t.Fatalf("GET %s: status=%d body=%s, want the text with no outline", path, response.Code, response.Body.String())
		}
	}
}

// TestADocumentWithNoTopLevelHeadingCarriesAnEmptyOutline: the outline of markdown with no
// top-level heading is the empty list, so a reader tells it from an answer that carries none.
func TestADocumentWithNoTopLevelHeadingCarriesAnEmptyOutline(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createArtifactIssue(t, handler)
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "plain.md", "content": "Some prose.\n\n> # Quoted\n",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create document: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/text?outline=true", nil, "alice")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"outline":[]`) {
		t.Fatalf("GET text?outline=true: status=%d body=%s, want the empty outline", response.Code, response.Body.String())
	}
}
