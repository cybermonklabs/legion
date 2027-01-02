package messagekit

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	Item      wirekit.ItemReads   `json:"-" dispatch:"private"`
	Followers []model.AskFollower `json:"-" dispatch:"private"`
}
