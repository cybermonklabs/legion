package conversations

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/dispatchwire/posts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// CommentSent is a comment as a request sent it. Actor gives whom the comment is recorded for, and Person the person who writes
// to an agent, or why the caller may not write so. Attempt says that the body names a delivery's attempt.
type CommentSent struct {
	comments.CommentPost
	Attempt bool
	Actor   func() (model.Actor, error)
	Person  func() (model.Actor, error)
	Reader  CommentReader
}

// PostComment writes a comment to the one thing that sent names, and answers it as its writer reads it. That thing is looked up
// before each rule about what the comment holds.
func (s *Server) PostComment(ctx context.Context, sent CommentSent) (displaymodel.PostedComment, error) {
	target, err := targetOf(sent)
	if err != nil {
		return displaymodel.PostedComment{}, err
	}
	if target.member == "agent" {
		if _, err := sent.Person(); err != nil {
			return displaymodel.PostedComment{}, err
		}
	}
	place, err := s.placeOf(ctx, target)
	if err != nil {
		return displaymodel.PostedComment{}, postRefusal(err)
	}
	writer := sent.Actor
	if place.direct() {
		writer = sent.Person
	}
	actor, err := writer()
	if err != nil {
		return displaymodel.PostedComment{}, err
	}
	if err := memberRefusal(sent.CommentPost, place); err != nil {
		return displaymodel.PostedComment{}, err
	}
	var direct *conversationkit.DirectPost
	if place.direct() {
		ctx, direct, err = s.directPostOf(ctx, sent.Reader, actor, *place.owner.SessionID, sent.Urgency, sent.ConnectedOnly)
		if err != nil {
			return displaymodel.PostedComment{}, postRefusal(err)
		}
	}
	posted, err := core.UnderWriteSchema(ctx, s.Server, func(ctx context.Context) (displaymodel.PostedComment, error) {
		return s.writePost(ctx, sent, place, actor, direct)
	})
	if err != nil {
		return displaymodel.PostedComment{}, postRefusal(err)
	}
	return posted, nil
}

func (s *Server) writePost(
	ctx context.Context, sent CommentSent, place postPlace, actor model.Actor, direct *conversationkit.DirectPost,
) (displaymodel.PostedComment, error) {
	kit := conversationkit.Of(s.Server)
	validated, err := kit.ValidComment(ctx, place.owner, inputOf(sent.CommentPost, place), actor, direct)
	if err != nil {
		return displaymodel.PostedComment{}, err
	}
	if sent.Urgency != nil && direct == nil {
		switch {
		case len(validated.Parties.Targets) == 0:
			return displaymodel.PostedComment{}, core.InputErrorf("urgency", apicode.InvalidInput,
				"urgency is for a text that is sent to an agent: name one in mentions, or leave urgency out")
		case !conversationkit.ValidMessageUrgency(*sent.Urgency):
			return displaymodel.PostedComment{}, core.InputErrorf("urgency", apicode.InvalidInput, "urgency must be one of low, med, high, blocking")
		}
		validated.Input.Urgency = sent.Urgency
	}
	var revision string
	written, err := kit.StoreComment(ctx, place.owner, validated, core.RecoveryHandle[core.CommentRecovery]{}, &revision)
	if err != nil {
		return displaymodel.PostedComment{}, err
	}
	return displaymodel.PostedComment{
		CommentItem: commentItemSent(written.Comment, revision, sent.Reader.trees()),
		WriterHears: displaymodel.WriterHears{
			AskWaitingOn: written.AskWaitingOn, People: written.People, JoinedThread: written.JoinedThread, Under: written.Under, Advice: written.Advice,
		},
	}, nil
}

func commentItemSent(comment model.Comment, revision string, trees bool) displaymodel.CommentItem {
	item := CommentItemOf(comment, revision, trees)
	item.Deliveries = displaymodel.DeliveriesOf(comment.ID, comment.Deliveries)
	return item
}

func inputOf(sent comments.CommentPost, place postPlace) core.CommentInput {
	return core.CommentInput{Actor: sent.Actor, CommentCreate: posts.CommentCreate{
		Body: sent.Body, Anchor: sent.Anchor, ReplyTo: place.replyTo, ReplyToBlock: sent.ReplyToBlock, Quote: sent.Quote, Occurrence: sent.Occurrence,
		AskID: place.ask, Mentions: sent.Mentions, Delivery: sent.Delivery, Turn: sent.Turn, Suggestion: sent.Suggestion,
		Visibility: sent.Visibility, Under: sent.Under, After: sent.After, RespondsTo: sent.RespondsTo,
	}}
}

// RepeatedPost is what the repeat of a request that wrote the comment id answers: the comment as it stands now, with what the kept
// answer alone can tell. Of a text to an agent whom its writer may not write to any more it says what it says of an unknown agent.
func (s *Server) RepeatedPost(ctx context.Context, reader CommentReader, id string, kept []byte) (any, error) {
	var heard displaymodel.WriterHears
	if err := json.Unmarshal(kept, &heard); err != nil {
		return nil, fmt.Errorf("read the kept answer of a comment's post: %w", err)
	}
	who, _, admitted := core.AdmittedCallerIn(ctx)
	if !admitted {
		return nil, core.ErrNoAdmittedCaller
	}
	comment, err := conversationkit.Of(s.Server).FreshComment(ctx, s.Deps.Store.Pool, who, id)
	if err != nil {
		return nil, err
	}
	unseen := false
	if comment.DirectSessionID == nil {
		err = s.postedPlaceRefusal(ctx, comment)
	} else {
		comment, unseen, err = s.directPostAsItsWriterSees(ctx, reader.Writer, comment, *comment.DirectSessionID)
	}
	if err != nil {
		return nil, err
	}
	revision, err := refs.WordsRevision(ctx, s.Deps.Store.Pool, refs.ItemComment, comment.ID)
	if err != nil {
		return nil, err
	}
	posted := displaymodel.PostedComment{CommentItem: commentItemSent(comment, revision, reader.trees()), WriterHears: heard}
	if unseen {
		return struct {
			displaymodel.PostedComment
			Recipients model.WriteRecipients `json:"write_recipients"`
		}{posted, model.WriteRecipients{Items: []model.WriteRecipient{}, EventIDs: []int64{}}}, nil
	}
	return posted, nil
}

// postedPlaceRefusal is why the caller may not write where comment stands, in the words of a new request for the same place.
func (s *Server) postedPlaceRefusal(ctx context.Context, comment model.Comment) error {
	switch {
	case comment.Answers != nil:
		return s.namedRowRefusal(ctx, routing.ProjectPathComment, *comment.Answers)
	case comment.AskID != nil:
		return s.namedRowRefusal(ctx, routing.ProjectPathAsk, *comment.AskID)
	case comment.IssueKey != nil:
		return s.namedRowRefusal(ctx, routing.ProjectPathIssue, *comment.IssueKey)
	}
	return s.namedRowRefusal(ctx, routing.ProjectPathArtifact, *comment.ArtifactID)
}
