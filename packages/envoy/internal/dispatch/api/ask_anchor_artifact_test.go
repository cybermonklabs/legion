package api

import (
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAskRoutesAnswerOverAnAnchorArtifactIDThatNamesNoDocument(t *testing.T) {
	t.Parallel()
	for _, stored := range []struct{ name, rawJSON, served string }{
		{name: "not a uuid", rawJSON: `"not-a-uuid"`, served: "not-a-uuid"},
		{name: "a json number", rawJSON: `5`},
	} {
		t.Run(stored.name, func(t *testing.T) {
			handler, database := newTestHandlerWithStore(t)
			issue := createInteractionIssue(t, handler, "TEST", "Anchored asks", "The quick brown fox jumps over the lazy dog")
			blockDocument, _ := secondDocument(t, handler, issue.Key)
			canonical := openAnchoredAsk(t, handler, issue.Key, "spec", "brown", "Why brown?")
			nameless := openAnchoredAsk(t, handler, issue.Key, "spec", "lazy", "Why lazy?")
			storeAnchorArtifactID(t, database, nameless, blockDocument, stored.rawJSON)
			want := anchorDocument(t, database, issue.PrimaryArtifactID)

			asks := issueAsks(t, handler, issue.Key)
			if len(asks) != 2 {
				t.Fatalf("the issue's ask list = %#v, want both asks", asks)
			}
			if got := asks[canonical].AnchorArtifact; got == nil || *got != want {
				t.Errorf("canonically anchored ask's anchor document = %#v, want %#v", got, want)
			}
			if got := asks[nameless].AnchorArtifact; got != nil {
				t.Errorf("issue ask list: the anchor's document = %#v, want none: its artifact_id names no document", *got)
			}
			if block := asks[nameless].BlockArtifact; block == nil || block.ID != blockDocument {
				t.Errorf("issue ask list: the ask's block document = %#v, want %q", block, blockDocument)
			}

			ask := singleAsk(t, handler, nameless)
			if ask.AnchorArtifact != nil {
				t.Errorf("single ask read: the anchor's document = %#v, want none", *ask.AnchorArtifact)
			}
			if ask.Anchor == nil || ask.Anchor.ArtifactID != stored.served {
				t.Errorf("single ask read: the anchor = %#v, want one whose artifact_id is %q", ask.Anchor, stored.served)
			}

			opened := openedAskAnchors(t, handler, issue.Key)
			if len(opened) != 2 {
				t.Fatalf("the issue's ask.opened events = %#v, want one for both asks", opened)
			}
			if got := opened[canonical]; got == nil || *got != want {
				t.Errorf("canonically anchored ask event's anchor document = %#v, want %#v", got, want)
			}
			if got := opened[nameless]; got != nil {
				t.Errorf("issue events: the anchor's ask.opened document = %#v, want none", *got)
			}
		})
	}
}

func askHits(response displaymodel.SearchResponse) map[string]displaymodel.SearchResult {
	hits := map[string]displaymodel.SearchResult{}
	for _, result := range response.Results {
		if result.Kind == "ask" {
			hits[result.ID] = result
		}
	}
	return hits
}

func TestSearchKeywordAnswersOverAnAnchorArtifactIDThatDoesNotCast(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Anchored ask search", "The quick brown fox jumps over the lazy dog")
	blockDocument, blockSlug := secondDocument(t, handler, issue.Key)
	canonical := openAnchoredAsk(t, handler, issue.Key, "spec", "brown", "Keep the quadrant appendix?")
	uncastable := openAnchoredAsk(t, handler, issue.Key, "spec", "lazy", "Keep the quadrant diagram?")
	storeAnchorArtifactID(t, database, uncastable, blockDocument, `"not-a-uuid"`)

	anchorHref := "/issues/" + issue.Key + "/spec?ask=" + canonical
	hits := askHits(searchResponse(t, handler, "q=quadrant"))
	if len(hits) != 2 {
		t.Fatalf("keyword search for quadrant found ask hits %v, want both asks", hits)
	}
	if href := hits[canonical].Href; href != anchorHref {
		t.Fatalf("canonically anchored ask hit's href = %q, want %q", href, anchorHref)
	}
	if href, want := hits[uncastable].Href, "/issues/"+issue.Key+"/artifacts/"+blockSlug+"?ask="+uncastable; href != want {
		t.Fatalf("uncastable anchor ask hit's href = %q, want its ask block's document %q", href, want)
	}
}

func TestSearchMeaningAnswersOverAnAnchorArtifactIDThatDoesNotCast(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "SRCH", "Anchored ask meaning", "The quick brown fox jumps over the lazy dog")
	blockDocument, blockSlug := secondDocument(t, handler, issue.Key)
	canonical := openAnchoredAsk(t, handler, issue.Key, "spec", "brown", "Keep the quadrant appendix?")
	uncastable := openAnchoredAsk(t, handler, issue.Key, "spec", "lazy", "Keep the quadrant diagram?")
	answerSearchAsk(t, handler, canonical, map[string]any{"selected": []string{"Yes"}, "text": "Yes, keep it."})
	answerSearchAsk(t, handler, uncastable, map[string]any{"selected": []string{"Yes"}, "text": "Yes, keep it."})
	storeAnchorArtifactID(t, database, uncastable, blockDocument, `"not-a-uuid"`)
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+canonical, angledVector(0.9, 2))
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+uncastable, angledVector(0.8, 3))
	processAllPending(t, database, embedder)

	anchorHref := "/issues/" + issue.Key + "/spec?ask=" + canonical
	response := searchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", response.Degraded)
	}
	hits := askHits(response)
	if len(hits) != 2 {
		t.Fatalf("meaning search found ask hits %v, want both asks", hits)
	}
	if href := hits[canonical].Href; href != anchorHref {
		t.Fatalf("canonically anchored ask hit's href = %q, want %q", href, anchorHref)
	}
	if href, want := hits[uncastable].Href, "/issues/"+issue.Key+"/artifacts/"+blockSlug+"?ask="+uncastable; href != want {
		t.Fatalf("uncastable anchor ask hit's href = %q, want its ask block's document %q", href, want)
	}
}

func TestRefsAndSearchPutAnAskWhoseAnchorDoesNotCastOnItsBlockDocument(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "SRCH", "Anchored ask graph", "The quick brown fox jumps over the lazy dog")
	blockDocument, blockSlug := secondDocument(t, handler, issue.Key)
	ask := openAnchoredAsk(t, handler, issue.Key, "spec", "brown", "Keep the quadrant appendix?")
	storeAnchorArtifactID(t, database, ask, blockDocument, `"not-a-uuid"`)

	node := graphEdges(t, handler, url.Values{"to": {"dispatch://" + issue.Key + "/ask/" + ask}}).Node
	wantParent := model.NodeParent{Kind: "artifact", ID: blockDocument, Ref: "dispatch://" + issue.Key + "/artifact/" + blockSlug,
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: blockDocument})}
	if node.Parent == nil || *node.Parent != wantParent {
		t.Fatalf("ask node's parent = %#v, want its ask block's document %#v", node.Parent, wantParent)
	}
}
