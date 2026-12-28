package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFallbackAskUploadsSeparateNewTextFromAnAttributedCopy(t *testing.T) {
	t.Parallel()
	for _, fixture := range []struct {
		block string
		body  string
	}{
		{"q4", `\*\*\*x@y.co/.%.@y.c\*\*\*\*o\*)`},
		{"q13", `\# mailto:[[x@y.co](mailto:x@y.co)]\(mailto:[x@y.co](mailto:x@y.co))[b.c@example.com](mailto:b.c@example.com))\*\*\*b\*\*&amp;period;\\[-agent-hostsx@y.co](mailto:-agent-hostsx@y.co)@example.com&amp;amp;[c@d.co](mailto:c@d.co)*`},
	} {
		t.Run(fixture.block, func(t *testing.T) {
			handler, database := blockAskHandler(t)
			issue := createInteractionIssue(t, handler, "TEST", "Independent upload "+fixture.block, "Context\n")
			owner := "/api/v1/issues/" + issue.Key
			markdown := "Context\n\n:::ask{#" + fixture.block + " urgency=\"med\" multiple=\"false\"}\n" + fixture.body + "\n:::\n"
			original := uploadDocument(t, handler, owner, "original.md", markdown)
			var originalAsk string
			testwait.UntilPolling(t, 20*time.Millisecond, "the independent upload's ask", func() (string, bool) {
				response := dispatchRequest(t, handler, http.MethodGet, owner+"/asks?state=all", nil, "alice")
				if response.Code != http.StatusOK {
					t.Fatalf("list asks: status=%d body=%s", response.Code, response.Body.String())
				}
				for _, ask := range decodeBody[[]model.Ask](t, response) {
					if ask.BlockID != nil && *ask.BlockID == fixture.block && ask.BlockArtifact != nil && ask.BlockArtifact.ID == original.Artifact.ID {
						originalAsk = ask.ID
						return ask.ID, true
					}
				}
				return response.Body.String(), false
			})
			fresh := documentMarkdown(t, handler, original.Artifact.ID)
			if !strings.Contains(fresh, ":::ask{#"+fixture.block+" ") || strings.Contains(fresh, "copied_from") {
				t.Fatalf("independent upload's stored text: %q", fresh)
			}
			copy := uploadDocument(t, handler, owner, "copied.md", fresh)
			awaitSettled(t, database, copy.Artifact.ID)
			available := agentText(t, handler, copy.Artifact.ID)
			if !strings.Contains(available, `copied_from="`+originalAsk+`"`) ||
				!strings.Contains(available, `copied_from_document="dispatch://`+issue.Key+`/artifact/original-md"`) {
				t.Fatalf("copy of ask %s did not attribute the original. Original %q, copy %q", originalAsk, fresh, available)
			}
			response := dispatchRequest(t, handler, http.MethodGet, owner+"/asks?state=all", nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("list asks after copy: status=%d body=%s", response.Code, response.Body.String())
			}
			for _, ask := range decodeBody[[]model.Ask](t, response) {
				if ask.BlockArtifact != nil && ask.BlockArtifact.ID == copy.Artifact.ID {
					t.Fatalf("the copied block opened a second ask %s beside %s", ask.ID, originalAsk)
				}
			}
			t.Logf("fixture %s independent text %q. Source ask %s. Copy text %q", fixture.block, fresh, originalAsk, available)
		})
	}
}
