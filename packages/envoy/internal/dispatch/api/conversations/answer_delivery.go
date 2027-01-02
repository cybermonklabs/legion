package conversations

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/listenerwire"
)

// deliveryAnswerGrant is the answer grant of a post's delivery to target, without its delivery
// identity: the answer route of the post's kind, the original recipient and the post as origin.
func deliveryAnswerGrant(post listenerwire.DispatchPost, target string) answerstore.Grant {
	route := listenerwire.AnswerMessageReply
	if post.Kind == listenerwire.DispatchPostComment {
		route = listenerwire.AnswerCommentReply
	}
	return answerstore.Grant{Recipient: target, Route: route, Origin: post.ID}
}

// answerDeliveryOf is the delivery identity that an answer key names for one attempt of a post's
// delivery: the same for every attempt of the delivery, so that the answer key stays the same after
// recovery or a move of the role (INFRA-204, "One answer"). A message's attempts already share their
// idempotency key (model.MessageIdempotencyKey). A comment mention's retry adds ":<attempt>" to its
// idempotency key (model.CommentMentionIdempotencyKey), which the answer identity leaves out:
// <comment>:<target>:<mode>.
func answerDeliveryOf(post listenerwire.DispatchPost, idempotencyKey string, attempt int) string {
	if post.Kind != listenerwire.DispatchPostComment || attempt < 2 {
		return idempotencyKey
	}
	return strings.TrimSuffix(idempotencyKey, ":"+strconv.Itoa(attempt))
}
