package wirekit

import (
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/posts"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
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
