package messagekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type AcceptedCommentDelivery struct {
	model.CommentDelivery
	Body string `json:"body"`
}
