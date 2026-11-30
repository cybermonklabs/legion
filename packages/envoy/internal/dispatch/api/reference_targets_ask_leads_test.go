package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// questionBlocks is a question's display tree as a document of blocks: each top-level block, read
// as a value so two trees compare by what they hold and not by their bytes.
func questionBlocks(t *testing.T, tree json.RawMessage) []any {
	t.Helper()
	var document struct {
		Type    string `json:"type"`
		Content []any  `json:"content"`
	}
	if err := json.Unmarshal(tree, &document); err != nil || document.Type != "doc" {
		t.Fatalf("the tree %s is no document of blocks: %v", tree, err)
	}
	return document.Content
}

// askQuestionTree is the question_tree GET /api/v1/asks/{id} answers a reader that sent
// Dispatch-Trees: 1, which a link to the ask titled it from before INFRA-6706.
func askQuestionTree(t *testing.T, handler http.Handler, id string) json.RawMessage {
	t.Helper()
	response := listRead(t, handler, "/api/v1/asks/"+id, listReadOptions{trees: true})
	if response.Code != http.StatusOK {
		t.Fatalf("read the ask: status=%d body=%s", response.Code, response.Body.String())
	}
	var read struct {
		Ask struct {
			QuestionTree json.RawMessage `json:"question_tree"`
		} `json:"ask"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil || len(read.Ask.QuestionTree) == 0 {
		t.Fatalf("the ask's read carries no question_tree: %v %s", err, response.Body.String())
	}
	return read.Ask.QuestionTree
}

// INFRA-6706 R2 and R3, and the architect's ruling of 2026-11-30 (option (a)): a label names an
// ask from the batched read, which with `ask_leading_blocks=true` gives each ask's member the
// leading blocks of the tree GET /api/v1/asks/{id} answers for its question: whole blocks, in
// order, up to and including the first at which their text reaches 240 runes.
//
//   - A question of many short blocks stops at the block that reaches 240 runes: three of six
//     blocks of 100 runes each.
//   - A question whose first block alone is over 240 runes sends that one block, whole.
//   - A question shorter than 60 characters in all sends every block: a label draws all of its
//     words with no ellipsis.
//
// Every block sent is the ask read's own block, so the label draws what it drew from the whole
// tree. A request without the option - absent, `false`, or any other value - is answered as
// before the option existed: no ask's member carries a tree, byte for byte the same body under
// the same ETag. Nor does a caller that sent no Dispatch-Trees get a tree with the option.
func TestReferenceTargetsGiveAnAsksLeadingBlocksOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	handler, _ := blockIndexHandler(t)
	createReferenceAPIProject(t, handler, "CORE")
	issue := createReferenceAPIIssue(t, handler, "CORE")
	paragraph := func(index int) string {
		return strings.Repeat(string(rune('a'+index)), 99) + "."
	}
	var short []string
	for index := range 6 {
		short = append(short, paragraph(index))
	}
	cases := []struct {
		name     string
		question string
		blocks   int
	}{
		{"many short blocks", strings.Join(short, "\n\n"), 3},
		{"a first block over 240 runes", strings.Repeat("long ", 60) + "end.\n\nSecond.\n\nThird.", 1},
		{"a question under 60 characters", "Ship it?\n\nYes or no.", 2},
	}
	references := make([]string, len(cases))
	ids := make([]string, len(cases))
	for index, item := range cases {
		ids[index] = createIssueAsk(t, handler, issue.Key, item.question)
		references[index] = "dispatch://" + issue.Key + "/ask/" + ids[index]
	}
	target := referenceTargetsOf(references...)

	asked := listRead(t, handler, target+"&ask_leading_blocks=true", listReadOptions{trees: true})
	if asked.Code != http.StatusOK {
		t.Fatalf("the read with ask_leading_blocks: status=%d body=%s", asked.Code, asked.Body.String())
	}
	members := decodeBody[model.ReferenceTargets](t, asked).Targets
	if len(members) != len(cases) {
		t.Fatalf("the read answered %d members, want %d", len(members), len(cases))
	}
	for index, item := range cases {
		whole := questionBlocks(t, askQuestionTree(t, handler, ids[index]))
		if len(whole) < item.blocks {
			t.Fatalf("%s: the ask read's tree holds %d blocks, want at least %d", item.name, len(whole), item.blocks)
		}
		if len(members[index].TextTree) == 0 {
			t.Fatalf("%s: the member carries no text_tree: %#v", item.name, members[index])
		}
		sent := questionBlocks(t, json.RawMessage(members[index].TextTree))
		if !reflect.DeepEqual(sent, whole[:item.blocks]) {
			t.Errorf("%s: the member's tree holds %d blocks %v, want the ask read's first %d %v",
				item.name, len(sent), sent, item.blocks, whole[:item.blocks])
		}
	}

	plain := listRead(t, handler, target, listReadOptions{trees: true})
	if plain.Code != http.StatusOK {
		t.Fatalf("the read without the option: status=%d body=%s", plain.Code, plain.Body.String())
	}
	for _, member := range decodeBody[model.ReferenceTargets](t, plain).Targets {
		if member.Kind != "ask" || member.Gone || member.Name == "" || len(member.TextTree) != 0 {
			t.Errorf("without the option the ask answered %#v, want its kind and name and no tree", member)
		}
	}
	for _, value := range []string{"false", "1", "yes"} {
		other := listRead(t, handler, target+"&ask_leading_blocks="+value, listReadOptions{trees: true})
		if other.Code != http.StatusOK || other.Body.String() != plain.Body.String() || other.Header().Get("ETag") != plain.Header().Get("ETag") {
			t.Errorf("ask_leading_blocks=%s answered status=%d etag=%q body=%s, want the default answer under its tag %q",
				value, other.Code, other.Header().Get("ETag"), other.Body.String(), plain.Header().Get("ETag"))
		}
	}
	if asked.Header().Get("ETag") == plain.Header().Get("ETag") {
		t.Errorf("the read with the option shares the default answer's ETag %q", plain.Header().Get("ETag"))
	}

	treeless := listRead(t, handler, target+"&ask_leading_blocks=true", listReadOptions{})
	if treeless.Code != http.StatusOK {
		t.Fatalf("the read without Dispatch-Trees: status=%d body=%s", treeless.Code, treeless.Body.String())
	}
	for _, member := range decodeBody[model.ReferenceTargets](t, treeless).Targets {
		if len(member.TextTree) != 0 {
			t.Errorf("a caller that sent no Dispatch-Trees was given a tree: %#v", member)
		}
	}
}
