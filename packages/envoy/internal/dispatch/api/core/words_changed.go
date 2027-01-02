package core

import "github.com/sjawhar/envoy/internal/dispatch/api/apicode"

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

// CommentMoved is the refusal of an edit over a text that the comment no longer has.
type CommentMoved struct {
	WordsRevision string `json:"-" dispatch:"private"`
}

func (*CommentMoved) Error() string {
	return "the comment's text changed after it was read, and nothing is written: read the comment again and change what it says"
}

// CommentMovedBody is the answer of a CommentMoved.
type CommentMovedBody struct {
	Code    string              `json:"code"`
	Error   string              `json:"error"`
	Current CommentMovedCurrent `json:"current"`
}

// CommentMovedCurrent is what the comment holds in the place of the text that an edit was made over.
type CommentMovedCurrent struct {
	WordsRevision string `json:"words_revision" description:"The revision of the comment's words now."`
}
