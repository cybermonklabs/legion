package wirekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/posts"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type CommentInput struct {
	posts.CommentCreate
	Actor   *model.Actor `json:"actor"`
	Urgency *string      `json:"-" dispatch:"private"`
	// SearchIntake and BeforeCommit are a message's (CreateMessageInput) that this comment carries:
	// the comment's one intent has the reason model.IntentReasonSearchIntake, and BeforeCommit runs
	// inside the write's transaction just before its commit, where its error refuses the write.
	SearchIntake bool                                `json:"-" dispatch:"private"`
	BeforeCommit func(context.Context, pgx.Tx) error `json:"-" dispatch:"private"`
	// ReplyTarget, ReplyThreadTarget and InheritedTarget are a person's issue-message reply's
	// (model.CommentEventPayload): IssueMessageComment sets them.
	ReplyTarget       string `json:"-" dispatch:"private"`
	ReplyThreadTarget string `json:"-" dispatch:"private"`
	InheritedTarget   bool   `json:"-" dispatch:"private"`
}

type CommentRecovery struct {
	CommentID    string `json:"comment_id"`
	LiveView     bool   `json:"live_view,omitempty"`
	JoinedThread string `json:"joined_thread,omitempty"`
	Under        string `json:"under,omitempty"`
}
