package core

import (
	"time"

	"github.com/sjawhar/envoy/dispatchwire/posts"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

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

type ReplayedComment struct {
	displaymodel.ShapedComment `dispatch:"private"`
	JoinedThread               string `json:"joined_thread,omitempty"`
	Under                      string `json:"under,omitempty"`
}

type IssueComment struct {
	Author model.Actor                     `json:"-" dispatch:"private"`
	Words  func(before model.Issue) string `json:"-" dispatch:"private"`
}

type CommentReads struct {
	CreatedAt time.Time           `json:"-" dispatch:"private"`
	Started   time.Time           `json:"-" dispatch:"private"`
	Project   string              `json:"-" dispatch:"private"`
	Parties   []string            `json:"-" dispatch:"private"`
	Item      ItemReads           `json:"-" dispatch:"private"`
	Followers []model.AskFollower `json:"-" dispatch:"private"`
}
