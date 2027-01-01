package core

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/posts"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type CommentInput struct {
	posts.CommentCreate
	Actor *model.Actor `json:"actor"`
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
