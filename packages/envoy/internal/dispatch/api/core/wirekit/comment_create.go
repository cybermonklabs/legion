package wirekit

import (
	"github.com/sjawhar/envoy/dispatchwire/posts"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CommentInput struct {
	posts.CommentCreate
	Actor   *model.Actor `json:"actor"`
	Urgency *string      `json:"-" dispatch:"private"`
}

type CommentRecovery struct {
	CommentID    string `json:"comment_id"`
	LiveView     bool   `json:"live_view,omitempty"`
	JoinedThread string `json:"joined_thread,omitempty"`
	Under        string `json:"under,omitempty"`
}
