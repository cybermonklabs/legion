package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

var WordsChangedRefusal = apicode.Refusal{Condition: apicode.WordsRevisionMoved, Code: apicode.NodeChanged}

// WordsChangedBody is a NODE_CHANGED of an edit of a comment's or an ask's words. Its number is
// that of the words, which a move of the node does not compare, so it is no current_revision
// (NodeChangedBody).
type WordsChangedBody struct {
	Code                 string `json:"code"`
	Error                string `json:"error"`
	Node                 string `json:"node"`
	CurrentWordsRevision string `json:"current_words_revision"`
}
