package conversationkit

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

type DirectPost struct {
	Actor          model.Actor `json:"-" dispatch:"private"`
	Session        string      `json:"-" dispatch:"private"`
	SendRequestKey *string     `json:"-" dispatch:"private"`
	Urgency        *string     `json:"-" dispatch:"private"`
	ConnectedOnly  bool        `json:"-" dispatch:"private"`
	LiveView       bool        `json:"-" dispatch:"private"`
	ReturnPending  bool        `json:"-" dispatch:"private"`
}

func (direct *DirectPost) mentions(input core.CommentInput) (string, threads.Parties, error) {
	target := "session:" + direct.Session
	if err := checkMentionRoute(target); err != nil {
		return "", threads.Parties{}, err
	}
	if len(input.Mentions) > 0 {
		return "", threads.Parties{}, core.Errorf(apicode.MentionInput,
			"a direct post goes to its session alone (%s) and takes no mentions, and this one names %s: leave mentions out, or post on an issue to reach another party",
			target, input.Mentions[0].Target)
	}
	delivery := "steer"
	if input.Delivery != nil {
		delivery = *input.Delivery
		if !listenerwire.IsDeliveryMode(delivery) {
			return "", threads.Parties{}, core.Errorf(apicode.MentionInput, "delivery must be one of btw, aside, steer")
		}
	}
	return delivery, threads.Parties{Targets: []string{target}, Named: true}, nil
}

func (direct *DirectPost) author() model.Actor {
	if direct == nil {
		return model.Actor{}
	}
	return direct.Actor
}

func (direct *DirectPost) attempt() core.AttemptDelivery {
	if direct == nil {
		return core.AttemptDelivery{}
	}
	return core.AttemptDelivery{Urgency: direct.Urgency, ConnectedOnly: direct.ConnectedOnly, RequestedBy: &direct.Actor}
}

func (direct *DirectPost) noted(ctx context.Context, comment model.Comment) {
	accesslog.NoteDirectMessage(ctx, comment.ID, direct.LiveView)
	for _, attempt := range comment.Deliveries {
		if attempt.Attempt == 1 && model.DeliveryTaken(attempt.State) && attempt.EnvelopeID != nil {
			accesslog.NoteDirectSend(ctx, comment.ID, *attempt.EnvelopeID)
			return
		}
	}
	accesslog.NoteDirectSend(ctx, comment.ID, "")
}

func (s *Server) awaitOneAttemptSettled(ctx context.Context, comment *model.Comment, intents []string) {
	if len(comment.Deliveries) != 1 {
		return
	}
	opened := comment.Deliveries[0]
	s.AwaitRelayOutcome(ctx, core.DeliveryWrite{PostKind: model.IntentPostComment, PostID: comment.ID, IntentIDs: intents}, intents,
		func(ctx context.Context) (bool, error) {
			settled, err := LoadReadersAttempt(ctx, s.Deps.Store.Pool, comment.ID, opened.Target, opened.Attempt)
			if err != nil {
				return false, err
			}
			comment.Deliveries = []model.CommentDelivery{settled}
			return settled.State != model.DeliveryStatePending, nil
		})
}

func (s *Server) QueueDirectPost(
	ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, post core.OwnDirectPost, attempt *model.CommentDelivery, intents *[]string,
) (model.Comment, *model.Event, error) {
	mentions := []model.Mention{MentionForTarget("session:"+post.Session, post.Delivery)}
	comment := model.Comment{
		ID: CommentRowID(), DirectSessionID: &post.Session, BroadcastID: post.BroadcastID, BroadcastPosition: post.BroadcastPosition,
		Author: post.Author, Body: post.Body, Mentions: mentions, Deliveries: []model.CommentDelivery{},
	}
	reads, err := ReadNewComment(ctx, tx, comment)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if !post.CreatedAt.IsZero() {
		reads.CreatedAt = post.CreatedAt
	}
	reads.Project, reads.Parties = graphstore.CommentScope("", "", post.Session, post.Author)
	stored, err := QueueCommentRow(ctx, tx, ledger, &comment, graphstore.VisibilityProject, "", reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if err := core.QueueExec(ledger, `
		insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, $2, $3, $4)
	`, comment.ID, mentions[0].Target, mentions[0].Delivery, mentions[0].SessionID); err != nil {
		return model.Comment{}, nil, err
	}
	if err := QueueMentionAttempt(ledger, comment.ID, mentions[0], post.Attempt, attempt); err != nil {
		return model.Comment{}, nil, err
	}
	references, err := s.QueueCommentReferences(ctx, tx, ledger, comment, reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	event, err := s.QueueCommentCreated(ctx, tx, ledger, core.SessionOwner(post.Session), &comment, "", CommentThreadTarget{}, "",
		references, CommentResolution{Mentions: mentions}, stored, reads)
	if err != nil {
		return model.Comment{}, nil, err
	}
	if err := QueueMentionIntents(ledger, comment, mentions, post.Attempt, intents); err != nil {
		return model.Comment{}, nil, err
	}
	return comment, event, nil
}

// LoadReadersAttempt is LoadCommentDelivery for the request's viewer, less what core.ReadersAttempt leaves out. One who may not read
// what became of a direct post gets its first attempt as it was committed, and pgx.ErrNoRows for each other: that there is a second
// tells that something became of the first. A write of Dispatch's own has no viewer and gets the attempt whole.
func LoadReadersAttempt(ctx context.Context, q core.Queryer, commentID, target string, attempt int) (model.CommentDelivery, error) {
	read, err := LoadCommentDelivery(ctx, q, commentID, target, attempt)
	if err != nil {
		return model.CommentDelivery{}, err
	}
	shown, withheld, err := core.ReadersAttempt(ctx, q, read)
	switch {
	case err != nil:
		return model.CommentDelivery{}, err
	case withheld && attempt != 1:
		return model.CommentDelivery{}, pgx.ErrNoRows
	case withheld:
		return core.AttemptsAsCommitted([]model.CommentDelivery{read})[0], nil
	}
	return shown, nil
}

// KeptAttempt is the attempt that stored answers, the kept body of a retry, and whether a message route answered it.
func KeptAttempt(ctx context.Context, q core.Queryer, stored []byte) (attempt model.CommentDelivery, onMessageRoute bool, err error) {
	var kept struct {
		model.CommentDelivery
		MessageID string `json:"message_id"`
	}
	if err := json.Unmarshal(stored, &kept); err != nil {
		return model.CommentDelivery{}, false, fmt.Errorf("decode a kept attempt: %w", err)
	}
	if kept.MessageID == "" {
		return kept.CommentDelivery, false, nil
	}
	target, err := core.MessageMention(ctx, q, kept.MessageID)
	kept.CommentID, kept.Target = kept.MessageID, core.Deref(target)
	return kept.CommentDelivery, true, err
}

// ProjectKeptAttempt is the kept answer of one more attempt to deliver a post, on a comment route or on a message route. A caller who
// may not read what became of it (core.ReadersAttempt) gets what their first answer would be now: the post's first attempt as it was
// committed, with no recipient. An agent goes on reading the post that it wrote once the session that it wrote to is hidden, so its
// repeat reaches the answer that was kept before. What an attempt leaves out for its reader, its kept answer leaves out too.
func ProjectKeptAttempt(ctx context.Context, q core.Queryer, stored []byte) ([]byte, error) {
	attempt, onMessageRoute, err := KeptAttempt(ctx, q, stored)
	if err != nil {
		return nil, err
	}
	shown, withheld, err := core.ReadersAttempt(ctx, q, attempt)
	if err != nil {
		return nil, err
	}
	if !withheld {
		if shown.ReplyID == attempt.ReplyID && shown.Error == attempt.Error {
			return stored, nil
		}
		var members map[string]json.RawMessage
		if err := json.Unmarshal(stored, &members); err != nil {
			return nil, fmt.Errorf("decode a kept attempt: %w", err)
		}
		if shown.ReplyID != attempt.ReplyID {
			members["reply_id"] = json.RawMessage("null")
		}
		if shown.Error != attempt.Error {
			members["error"] = json.RawMessage(`"` + contracts.HiddenDeliveryCause + `"`)
		}
		return contracts.EncodeInStoredOrder(stored, members)
	}
	first, err := LoadReadersAttempt(ctx, q, attempt.CommentID, attempt.Target, 1)
	if err != nil {
		return nil, err
	}
	var committed any = first
	if onMessageRoute {
		committed = core.MessageDeliveryOf(first)
	}
	body, err := json.Marshal(committed)
	if err != nil {
		return nil, err
	}
	return json.Marshal(core.RecipientJSON{Body: body, Recipients: &model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}})
}
