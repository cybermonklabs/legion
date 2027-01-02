package conversationkit

import (
	"context"
	"errors"
	"fmt"

	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/listenerwire"
)

func MessageBody(body string, blank apicode.Code) (string, error) {
	body = pmdoc.LineFeeds(body)
	if strings.TrimSpace(body) == "" {
		return "", core.Errorf(blank, "message body is required")
	}
	if err := core.BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return "", err
	}
	return body, nil
}

func MessageReplyInputRefusal(inReplyTo, block, quote *string, occurrence *int) error {
	if block != nil && inReplyTo == nil {
		return core.Errorf(apicode.InvalidMessage, "in_reply_to_block requires in_reply_to, the message whose block it names")
	}
	return ReplyQuoteRefusal(apicode.InvalidMessage, "in_reply_to_block", block, quote, occurrence)
}

func (s *Server) MessageReplyParentRefusal(ctx context.Context, q core.Queryer, inReplyTo *string, key, session string) error {
	if inReplyTo == nil {
		return nil
	}
	refusal := core.Errorf(apicode.MessageInput, "in_reply_to must identify a message on this issue")
	if key == "" {
		refusal = core.Errorf(apicode.MessageInput, "in_reply_to must identify a message of this session's conversation")
	}
	if !isRowID(*inReplyTo) {
		return refusal
	}
	var found bool
	var err error
	if key == "" {
		err = q.QueryRow(ctx, `select exists (select 1 from comments where id = $1 and direct_session_id = $2)`,
			*inReplyTo, session).Scan(&found)
		if err == nil && found {
			found, err = s.SeesNamedDirectPost(ctx, q, *inReplyTo)
		}
	} else {
		err = q.QueryRow(ctx, `select exists (select 1 from comments where id = $1 and issue_key = $2)`,
			*inReplyTo, key).Scan(&found)
	}
	if err != nil {
		return fmt.Errorf("read the post in_reply_to names: %w", err)
	}
	if !found {
		return refusal
	}
	return nil
}

func ThreadDelivery(ctx context.Context, q core.Queryer, key, id string, recipientSQL func(post string) string) (*string, string, error) {
	if !isRowID(id) {
		return nil, "", nil
	}
	var target, delivery *string
	err := q.QueryRow(ctx, `
		with head as (select coalesce(c.reply_to, c.id) as id from comments c where c.id = $1 and c.issue_key = $2),
		thread as (
			select head.id,
			       `+recipientSQL("head.id")+` as target
			from head)
		select thread.target,
		       (select d.delivery from comment_deliveries d join comments t on t.id = d.comment_id
		        where (t.id = thread.id or t.reply_to = thread.id)
		          and (d.target = thread.target or 'session:' || d.session_id = thread.target)
		        order by d.created_at desc, t.created_at desc, t.id desc, d.target desc, d.attempt desc limit 1)
		from thread`, id, key).Scan(&target, &delivery)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && target == nil {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if delivery == nil {
		return target, "steer", nil
	}
	return target, *delivery, nil
}

// IssueMessageComment is the comment that a message of the issue is stored as. byPerson says whether a
// person writes it, asked only of a reply that names no target: that one goes to its thread's recipient.
func (s *Server) IssueMessageComment(ctx context.Context, q core.Queryer, key string, input core.CreateMessageInput, byPerson func() bool) (core.CommentInput, error) {
	target, delivery, err := ValidateMessageDelivery(input.Target, input.Delivery)
	if err != nil {
		return core.CommentInput{}, err
	}
	if input.Urgency != nil && !ValidMessageUrgency(*input.Urgency) {
		return core.CommentInput{}, core.Errorf(apicode.MessageInput, "urgency must be one of low, med, high, blocking")
	}
	if err := MessageReplyInputRefusal(input.InReplyTo, input.InReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return core.CommentInput{}, err
	}
	if err := s.MessageReplyParentRefusal(ctx, q, input.InReplyTo, key, ""); err != nil {
		return core.CommentInput{}, err
	}
	threadTarget, inherited := "", false
	if target == nil && input.InReplyTo != nil && byPerson() {
		if target, delivery, err = ThreadDelivery(ctx, q, key, *input.InReplyTo, core.MessageMentionSQL); err != nil {
			return core.CommentInput{}, err
		}
		threadTarget, inherited = core.Deref(target), target != nil
	} else if target != nil && input.InReplyTo != nil {
		rootTarget, _, err := ThreadDelivery(ctx, q, key, *input.InReplyTo, core.MessageMentionSQL)
		if err != nil {
			return core.CommentInput{}, err
		}
		threadTarget = core.Deref(rootTarget)
		inherited = input.InheritTarget && threadTarget != "" && threadTarget == *target
	}
	comment := core.CommentInput{
		CommentCreate: posts.CommentCreate{
			Body: input.Body, ReplyTo: input.InReplyTo, ReplyToBlock: input.InReplyToBlock, Quote: input.Quote, Occurrence: input.Occurrence,
		},
		Actor: input.Actor, Urgency: input.Urgency, SearchIntake: input.SearchIntake, BeforeCommit: input.BeforeCommit,
	}
	if input.InReplyTo != nil {
		comment.ReplyTarget, comment.ReplyThreadTarget, comment.InheritedTarget = core.Deref(target), threadTarget, inherited
	}
	if target != nil {
		comment.Mentions = []struct {
			Target string `json:"target" required:"true"`
		}{{Target: *target}}
		comment.Delivery = &delivery
	}
	return comment, nil
}

func ValidMessageUrgency(value string) bool {
	return slices.Contains(pmdoc.AskUrgencyChoices, value)
}

func ValidateMessageDelivery(target *string, delivery *string) (*string, string, error) {
	if target == nil && delivery == nil {
		return nil, "", nil
	}
	if target == nil || strings.TrimSpace(*target) == "" {
		return nil, "", core.Errorf(apicode.MessageInput, "delivery requires target")
	}
	if delivery == nil || !listenerwire.IsDeliveryMode(*delivery) {
		return nil, "", core.InputErrorf("delivery", apicode.MessageInput, "delivery must be one of btw, aside, steer")
	}
	parsed, err := model.ParseRoute(*target)
	if err != nil || (parsed.Kind != "role" && parsed.Kind != "session") {
		return nil, "", core.Errorf(apicode.MessageInput, "target must be role:<name> or session:<id>")
	}
	canonical := parsed.Kind + ":" + parsed.ID
	return &canonical, *delivery, nil
}
