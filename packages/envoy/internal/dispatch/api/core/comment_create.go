package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CommentInput struct {
	Body         string             `json:"body"`
	Anchor       *model.AnchorInput `json:"anchor"`
	ReplyTo      *string            `json:"reply_to"`
	ReplyToBlock *string            `json:"reply_to_block"`
	Quote        *string            `json:"quote"`
	Occurrence   *int               `json:"occurrence"`
	AskID        *string            `json:"ask_id"`
	Mentions     []struct {
		Target string `json:"target" required:"true"`
	} `json:"mentions"`
	Delivery   *string `json:"delivery"`
	Turn       *string `json:"turn"`
	Suggestion *struct {
		ReplaceWith string `json:"replace_with"`
	} `json:"suggestion"`
	Visibility string       `json:"visibility" enum:"project,author"`
	Under      *string      `json:"under" description:"The dispatch:// address of the node of the issue's conversation tree the comment is written under: the issue itself, which writes it at the top of the tree, a requirement or a check of the issue, a rejected one included, or an ask or a comment of the issue, which makes it the reply to that ask or comment."`
	After      *string      `json:"after" description:"With under, the dispatch:// address of the node right above the comment's place among the nodes that stand right under under, or under's own address for the first place. The comment stays at that place whatever is written later. A rejected or withdrawn node stays on the page, so after may name it. Without after, the comment stands after every node under under made before it."`
	RespondsTo *string      `json:"responds_to" description:"The dispatch:// address of an earlier ask or comment of the issue that stands right under the same node of the issue's conversation tree as this comment, dispatch://KEY/ask/<id> or dispatch://KEY/comment/<id>: the row this comment responds to. Without under the comment is written under that same node, and without after it stands after that row and the rows that respond to it."`
	Actor      *model.Actor `json:"actor"`
}

type CommentRecovery struct {
	CommentID    string `json:"comment_id"`
	JoinedThread string `json:"joined_thread,omitempty"`
	Under        string `json:"under,omitempty"`
}

type ReplayedComment struct {
	model.Comment
	JoinedThread string `json:"joined_thread,omitempty"`
	Under        string `json:"under,omitempty"`
}

type IssueComment struct {
	Author model.Actor                     `json:"-" dispatch:"private"`
	Words  func(before model.Issue) string `json:"-" dispatch:"private"`
}
