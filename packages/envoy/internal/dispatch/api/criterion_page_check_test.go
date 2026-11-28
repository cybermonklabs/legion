package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// criterionPageServes is the kind of the tuple a `serves` pointer states, out of the node that
// holds the pointer to each node it names.
const criterionPageServes = "serves"

// criterionPageItemBlocks is the item's own blocks read, GET /api/v1/comments/{id}/blocks or GET
// /api/v1/messages/{id}/blocks as alice: its current blocks in body order, each with its id and its
// reference. It fails unless the read answers the item indexed.
func criterionPageItemBlocks(t *testing.T, handler http.Handler, kind refs.ItemKind, id string) []model.ItemBlock {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/"+string(kind)+"s/"+id+"/blocks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the blocks of the %s %s: status=%d body=%s", kind, id, response.Code, response.Body.String())
	}
	read := decodeBody[model.ItemBlocks](t, response)
	if !read.Indexed {
		t.Fatalf("the blocks read of the %s %s answers it not indexed: %s", kind, id, response.Body.String())
	}
	return read.Blocks
}

// criterionPageParent is the parent read answers for the node of kind and id, as `<kind>:<id>`,
// "none" where it answers the node with none, and "absent" where it answers no such node.
func criterionPageParent(read treeAnswer, kind, id string) string {
	held := read.nodesNamed(kind, id)
	switch {
	case len(held) == 0:
		return "absent"
	case held[0].Parent == nil:
		return "none"
	}
	return held[0].Parent.Kind + ":" + held[0].Parent.ID
}

// criterionPagePlacement is the placement read answers: every node's parent by the node's
// `<kind>:<id>` (criterionPageParent), and every serves tuple, `<kind>:<id> serves <kind>:<id>`,
// sorted.
func criterionPagePlacement(read treeAnswer) (map[string]string, []string) {
	parents := make(map[string]string, len(read.Nodes))
	for _, node := range read.Nodes {
		parents[node.Kind+":"+node.ID] = criterionPageParent(read, node.Kind, node.ID)
	}
	var serves []string
	for _, tuple := range read.Tuples {
		if tuple.Kind == criterionPageServes {
			serves = append(serves, tuple.From.Kind+":"+tuple.From.ID+" serves "+tuple.To.Kind+":"+tuple.To.ID)
		}
	}
	slices.Sort(serves)
	return parents, serves
}

// criterionPageServing is the id of each node from which read answers a serves tuple to the node
// of kind and id, in the answer's order.
func criterionPageServing(read treeAnswer, kind, id string) []string {
	var from []string
	for _, tuple := range read.Tuples {
		if tuple.Kind == criterionPageServes && tuple.To == treeEnd(kind, id) {
			from = append(from, tuple.From.ID)
		}
	}
	return from
}

// criterionPageRefusal writes markdown at the end of the issue key's document slug through the
// document's edit route, as alice, and answers the status and the refusal the route sends.
func criterionPageRefusal(t *testing.T, handler http.Handler, key, slug, markdown string) (int, refusalAnswer, string) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts/"+slug+"/edits", map[string]any{
		"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": markdown}}, "summary": "a pointer outside its targets",
	}, "alice")
	var refusal refusalAnswer
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return response.Code, refusal, response.Body.String()
}

// criterionPageFragment is one fragment of an issue's room the round trip writes: the document
// whose fragment it is (its artifact id and the name its upload takes), the block of that document
// whose words change and its node, and the words before and after the change, which differ by one
// word.
type criterionPageFragment struct {
	what, artifactID, name, block, node, words, changed string
}

// criterionPageRoundTrip reads fragment's document through its text read with its blocks (GET
// /api/v1/artifacts/{id}/text?blocks=true), the rendering the room holds of that fragment, changes
// fragment's words to its changed words inside the byte range the read gives its block, and
// uploads that rendering as the document's name, as alice, as a person writes a document back.
func criterionPageRoundTrip(t *testing.T, handler http.Handler, key string, fragment criterionPageFragment) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+fragment.artifactID+"/text?blocks=true", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the text of %s of %s: status=%d body=%s", fragment.what, key, response.Code, response.Body.String())
	}
	read := decodeBody[artifactText](t, response)
	if read.Blocks == nil {
		t.Fatalf("the text read of %s of %s answers no blocks: %s", fragment.what, key, response.Body.String())
	}
	at := slices.IndexFunc(*read.Blocks, func(block model.ArtifactBlock) bool { return block.ID == fragment.block })
	if at < 0 {
		t.Fatalf("the text read of %s of %s answers no block %s: %s", fragment.what, key, fragment.block, response.Body.String())
	}
	block := (*read.Blocks)[at]
	held := read.Markdown[block.From:block.To]
	if strings.Count(held, fragment.words) != 1 {
		t.Fatalf("the rendering of %s of %s holds %s as %q, want its words %q once", fragment.what, key, fragment.block, held, fragment.words)
	}
	written := read.Markdown[:block.From] + strings.Replace(held, fragment.words, fragment.changed, 1) + read.Markdown[block.To:]
	uploadAs(t, handler, key, fragment.name, written, "alice")
}
