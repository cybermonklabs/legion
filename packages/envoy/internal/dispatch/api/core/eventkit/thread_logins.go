package eventkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func CommentThread(comment model.Comment) string {
	switch {
	case comment.AskID != nil:
		return *comment.AskID
	case comment.ReplyTo != nil:
		return *comment.ReplyTo
	}
	return comment.ID
}

func DirectThreadLogins(root model.Actor) []string {
	if root.Kind != "user" {
		return []string{}
	}
	return events.MovedLogins(nil, root.ID)
}
