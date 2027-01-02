package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/model"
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
