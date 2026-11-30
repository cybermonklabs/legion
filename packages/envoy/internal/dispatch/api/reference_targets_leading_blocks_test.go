package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// treeBlocks is a text's display tree as a document of blocks: each top-level block, read as a
// value so two trees compare by what they hold and not by their bytes.
func treeBlocks(t *testing.T, tree json.RawMessage) []any {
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

// ownTree is the tree of an item's text that the item's own read answers a reader that sent
// Dispatch-Trees: 1, which a link to the item titled it from before INFRA-6706: GET
// /api/v1/asks/{id}'s question_tree, GET /api/v1/comments/{id}'s body_tree, and GET
// /api/v1/issues/{key}/messages/{id}'s body_tree.
func ownTree(t *testing.T, handler http.Handler, issueKey, kind, id string) json.RawMessage {
	t.Helper()
	target := map[string]string{
		"ask":     "/api/v1/asks/" + id,
		"comment": "/api/v1/comments/" + id,
		"message": "/api/v1/issues/" + issueKey + "/messages/" + id,
	}[kind]
	response := listRead(t, handler, target, listReadOptions{trees: true})
	if response.Code != http.StatusOK {
		t.Fatalf("read the %s: status=%d body=%s", kind, response.Code, response.Body.String())
	}
	var read struct {
		Ask struct {
			QuestionTree json.RawMessage `json:"question_tree"`
		} `json:"ask"`
		Comment struct {
			BodyTree json.RawMessage `json:"body_tree"`
		} `json:"comment"`
		Message struct {
			BodyTree json.RawMessage `json:"body_tree"`
		} `json:"message"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
		t.Fatalf("decode the %s's read: %v %s", kind, err, response.Body.String())
	}
	tree := map[string]json.RawMessage{"ask": read.Ask.QuestionTree, "comment": read.Comment.BodyTree, "message": read.Message.BodyTree}[kind]
	if len(tree) == 0 {
		t.Fatalf("the %s's read carries no tree: %s", kind, response.Body.String())
	}
	return tree
}

// INFRA-6706 R2 and R3, and the architect's rulings of 2026-11-30: a label names an ask, a
// comment or a message from the names read, which with `leading_blocks=true` gives each such
// member the leading blocks of the tree the item's own read answers for its text: whole blocks,
// in order, up to and including the first at which their text reaches 240 runes. For each kind:
//
//   - A text of many short blocks stops at the block that reaches 240 runes: three of six
//     blocks of 100 runes each.
//   - A text whose first block alone is over 240 runes sends that one block, whole.
//   - A text shorter than 60 characters in all sends every block: a label draws all of its words
//     with no ellipsis.
//
// Every block sent is the item read's own block, so the label draws what it drew from the whole
// tree. A request without the option - absent, `false`, `1` or `yes` - is answered as before the
// option existed: no such member carries a tree, byte for byte the same body under the same ETag.
// Nor does a caller that sent no Dispatch-Trees get a tree with the option.
func TestReferenceTargetsGiveLeadingBlocksOnlyWhenAsked(t *testing.T) {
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
	texts := []struct {
		name   string
		text   string
		blocks int
	}{
		{"many short blocks", strings.Join(short, "\n\n"), 3},
		{"a first block over 240 runes", strings.Repeat("long ", 60) + "end.\n\nSecond.\n\nThird.", 1},
		{"a text under 60 characters", "Ship it?\n\nYes or no.", 2},
	}
	type item struct {
		name, kind, id string
		blocks         int
	}
	var items []item
	var references []string
	for _, kind := range []string{"ask", "comment", "message"} {
		for _, text := range texts {
			var id string
			switch kind {
			case "ask":
				id = createIssueAsk(t, handler, issue.Key, text.text)
			case "comment":
				id = createReferenceAPIComment(t, handler, issue.Key, text.text).ID
			case "message":
				id = createIssueMessage(t, handler, issue.Key, map[string]any{"body": text.text}, "alice").ID
			}
			items = append(items, item{name: kind + ", " + text.name, kind: kind, id: id, blocks: text.blocks})
			references = append(references, "dispatch://"+issue.Key+"/"+kind+"/"+id)
		}
	}
	target := referenceTargetsOf(references...)

	asked := listRead(t, handler, target+"&leading_blocks=true", listReadOptions{trees: true})
	if asked.Code != http.StatusOK {
		t.Fatalf("the read with leading_blocks: status=%d body=%s", asked.Code, asked.Body.String())
	}
	members := decodeBody[model.ReferenceTargets](t, asked).Targets
	if len(members) != len(items) {
		t.Fatalf("the read answered %d members, want %d", len(members), len(items))
	}
	for index, item := range items {
		whole := treeBlocks(t, ownTree(t, handler, issue.Key, item.kind, item.id))
		if len(whole) < item.blocks {
			t.Fatalf("%s: the item read's tree holds %d blocks, want at least %d", item.name, len(whole), item.blocks)
		}
		if len(members[index].TextTree) == 0 {
			t.Errorf("%s: the member carries no text_tree: %#v", item.name, members[index])
			continue
		}
		sent := treeBlocks(t, json.RawMessage(members[index].TextTree))
		if !reflect.DeepEqual(sent, whole[:item.blocks]) {
			t.Errorf("%s: the member's tree holds %d blocks %v, want the item read's first %d %v",
				item.name, len(sent), sent, item.blocks, whole[:item.blocks])
		}
	}

	plain := listRead(t, handler, target, listReadOptions{trees: true})
	if plain.Code != http.StatusOK {
		t.Fatalf("the read without the option: status=%d body=%s", plain.Code, plain.Body.String())
	}
	for index, member := range decodeBody[model.ReferenceTargets](t, plain).Targets {
		if member.Kind != items[index].kind || member.Gone || member.Name == "" || len(member.TextTree) != 0 {
			t.Errorf("without the option %s answered %#v, want its kind and name and no tree", items[index].name, member)
		}
	}
	for _, value := range []string{"false", "1", "yes"} {
		other := listRead(t, handler, target+"&leading_blocks="+value, listReadOptions{trees: true})
		if other.Code != http.StatusOK || other.Body.String() != plain.Body.String() || other.Header().Get("ETag") != plain.Header().Get("ETag") {
			t.Errorf("leading_blocks=%s answered status=%d etag=%q body=%s, want the default answer under its tag %q",
				value, other.Code, other.Header().Get("ETag"), other.Body.String(), plain.Header().Get("ETag"))
		}
	}
	if asked.Header().Get("ETag") == plain.Header().Get("ETag") {
		t.Errorf("the read with the option shares the default answer's ETag %q", plain.Header().Get("ETag"))
	}

	treeless := listRead(t, handler, target+"&leading_blocks=true", listReadOptions{})
	if treeless.Code != http.StatusOK {
		t.Fatalf("the read without Dispatch-Trees: status=%d body=%s", treeless.Code, treeless.Body.String())
	}
	for index, member := range decodeBody[model.ReferenceTargets](t, treeless).Targets {
		if len(member.TextTree) != 0 {
			t.Errorf("%s: a caller that sent no Dispatch-Trees was given a tree: %#v", items[index].name, member)
		}
	}
}
