package apitest

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

const (
	referencesAccessAnchored       = "anchored comment"
	referencesAccessQuestionMember = "question_document"
)

// The question_document of the seed's anchored comment, as a normalized answer holds it for a
// reader who may not read the document the comment is anchored to. The comment has no other input,
// so without its anchor it resolves against the spec of its own issue.
const (
	OwnAnchorUnreadable = `null`
	OwnAnchorLeftOut    = `"{L3's spec}"`
	OwnAnchorNamed      = `"{third moved document}"`
)

// TakeOwnAnchorDocuments requires each question_document that answer, the normalized answer of server
// to read, holds for the seed's anchored comment to be one of want, and answers answer without them,
// so that a comparison of two servers' answers keeps every other member exact. The member stands on
// the comment's own node and on the parent of the comment's block; a parent of any other node, and
// the via of a backlink, which names the comment by its kind and id alone, are left in the answer. A member left out of either is a failure, and so is a read of the comment
// itself that answers no node of it, or an outbound one that answers no block of it.
func TakeOwnAnchorDocuments(t testing.TB, server string, read ReferencesAccessRead, answer []byte, want ...string) []byte {
	t.Helper()
	status, body, _ := bytes.Cut(answer, []byte(" "))
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var decoded any
	if err := decoder.Decode(&decoded); err != nil {
		t.Errorf("%s: %s answers no JSON: %s", read.Name, server, answer)
		return answer
	}
	held := map[string]int{}
	takeOwnAnchorDocuments(decoded, "", "", func(role string, node map[string]any) {
		held[role]++
		value := "no member"
		if document, present := node[referencesAccessQuestionMember]; present {
			encoded, err := json.Marshal(document)
			if err != nil {
				t.Fatalf("encode the document of the anchored comment: %v", err)
			}
			value = string(encoded)
		}
		if !slices.Contains(want, value) {
			t.Errorf("%s: %s gives the anchored comment's %s the question_document %s, want %s",
				read.Name, server, role, value, strings.Join(want, " or "))
		}
		delete(node, referencesAccessQuestionMember)
	})
	outbound := strings.Contains(read.Name, "from="+referencesAccessAnchored+" ")
	if inbound := strings.Contains(read.Name, "to="+referencesAccessAnchored+" "); (inbound || outbound) && held[ownAnchorNode] == 0 {
		t.Errorf("%s: %s answers no node of the anchored comment: %s", read.Name, server, answer)
	}
	if outbound && held[ownAnchorBlockParent] == 0 {
		t.Errorf("%s: %s answers no block of the anchored comment: %s", read.Name, server, answer)
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		t.Fatalf("encode the answer without the anchored comment's documents: %v", err)
	}
	return slices.Concat(status, []byte(" "), encoded)
}

const (
	ownAnchorNode        = "own node"
	ownAnchorBlockParent = "block's parent"
)

func takeOwnAnchorDocuments(value any, key, holder string, take func(role string, node map[string]any)) {
	switch value := value.(type) {
	case map[string]any:
		id, _ := value["id"].(string)
		if value["kind"] == "comment" && id == "{"+referencesAccessAnchored+"}" {
			switch {
			case key == "via":
			case key != "parent":
				take(ownAnchorNode, value)
			case strings.HasPrefix(holder, "comment/{"+referencesAccessAnchored+"}#"):
				take(ownAnchorBlockParent, value)
			}
		}
		for name, member := range value {
			takeOwnAnchorDocuments(member, name, id, take)
		}
	case []any:
		for _, member := range value {
			takeOwnAnchorDocuments(member, key, holder, take)
		}
	}
}
