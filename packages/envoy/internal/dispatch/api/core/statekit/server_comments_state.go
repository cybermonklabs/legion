package statekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/eventkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/messagekit"
)

type ServerCommentsState struct {
	SettleNotices *eventkit.SettleNotices `json:"-" dispatch:"private"`
	// commentLists keeps each comment list a read built, so the next build reads only the comments
	// written since (comment_list_rows.go).
	CommentLists *messagekit.CommentListCache `json:"-" dispatch:"private"`
}
