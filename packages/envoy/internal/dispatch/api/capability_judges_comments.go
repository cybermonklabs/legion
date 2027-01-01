package api

import (
	"context"
	apiMoveContext "context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	_ = core.DeclareCapabilityJudge("PATCH /api/v2/comments/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeCommentEdit(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/comments/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeCommentDelete(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("PUT /api/v2/comments/{id}/state", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeCommentState(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("PUT /api/v2/comments/{id}/followers/{session_id}", judgeThreadFollower)
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/comments/{id}/followers/{session_id}", judgeThreadFollower)
)

func judgeThreadFollower(_ *core.Server, ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	follows := step.Route.Method != http.MethodDelete
	sessionID, refusal := judgeFollowerSession(ctx, q, caller, step, follows)
	err := conversations.DirectPostWriteRefusal(ctx, q, step.Path.PathValue("id"))
	if refusal != nil && (err == nil || errors.Is(err, core.ErrStepTargetUnreadable)) {
		err = refusal
	}
	if err != nil {
		return nil, err
	}
	_, err = followableThread(ctx, q, core.ApiV2, step.Path.PathValue("id"), sessionID, follows)
	return nil, err
}

func (s *server) judgeCommentEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	return s.judgeCommentEditOf(ctx, q, caller, step, step.Decoded.Body.(conversations.EditCommentInput))
}

func (s *server) judgeCommentEditOf(
	ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, input conversations.EditCommentInput,
) (*core.RuleAtCall, error) {
	if err := conversations.DirectPostWriteRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	writer, err := correctionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, step.Decoded.SessionSent())
	if err != nil {
		return nil, err
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	prose := step.MemberSent("body")
	if prose {
		if err := conversations.EditCommentRefusal(input, false); err != nil {
			return nil, err
		}
	}
	comment, err := s.correctedComment(ctx, q, step.Path.PathValue("id"), writer, "edit")
	if err != nil {
		return nil, err
	}
	if _, err := s.CommentArtifactName(ctx, q, comment); err != nil {
		return core.MissingRowAtCall(err, core.AnchorDocumentAtCall())
	}
	if input.WordsRevision != nil {
		if err := refs.RefuseChangedWords(ctx, q, refs.ItemComment, comment.ID, *input.WordsRevision); err != nil {
			return nil, err
		}
	}
	if prose {
		index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, comment.ID)
		if err != nil {
			return nil, err
		}
		if _, err := refs.PlanItemIndex(index.Edited(), refs.ItemComment, comment.ID, input.Body, s.Deps.Origins, time.Now(), nil, input.CarriedEdit()); err != nil {
			return nil, conversations.CarriedBlocksRefusal(err)
		}
	}
	return s.threadMarkAtCall(ctx, q, comment)
}

func (s *server) judgeCommentDelete(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if err := conversations.DirectPostWriteRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	input, _ := step.Decoded.Body.(core.ActorInput)
	writer, err := correctionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, step.Decoded.SessionSent())
	if err != nil {
		return nil, err
	}
	comment, err := s.correctedComment(ctx, q, step.Path.PathValue("id"), writer, "delete")
	if err != nil {
		return nil, err
	}
	if _, err := s.CommentArtifactName(ctx, q, comment); err != nil {
		return core.MissingRowAtCall(err, core.AnchorDocumentAtCall())
	}
	if comment.Suggestion != nil && comment.Anchor != nil && comment.Suggestion.Accepted == nil {
		artifact, err := core.LoadArtifactRowByID(ctx, q, comment.Anchor.ArtifactID)
		if err != nil {
			return nil, err
		}
		if plan, err := judgePlanSuggestionRemoval(ctx, q, caller.Writing(writer), artifact); err != nil || plan != nil {
			return plan, err
		}
		return core.RuleAtCallOf(apicode.InvalidOp,
			"the pending suggestion is rejected out of the live document, which only the call itself writes"), nil
	}
	return s.threadMarkAtCall(ctx, q, comment)
}

func (s *server) correctedComment(ctx context.Context, q core.Queryer, id string, writer model.Actor, verb string) (model.Comment, error) {
	comment, err := s.LoadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, err
	}
	if _, _, err := core.OwnerStatus(ctx, core.OwnerOf(comment.IssueKey, comment.ArtifactID), core.PooledOwnerRead(q), core.ReadsDeleted); err != nil {
		return model.Comment{}, err
	}
	return comment, conversations.CommentCorrectionRefusal(ctx, comment, writer, verb)
}

func (s *server) judgeCommentState(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if err := conversations.DirectPostWriteRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	var sent conversations.CommentStateInput
	var actor model.Actor
	switch body := step.Decoded.Body.(type) {
	case conversations.ResolveCommentStateInput:
		sent = conversations.CommentStateInput(body)
		writer, err := core.IssueWriterOf(ctx, q, caller, body.Actor)
		if err != nil {
			return nil, err
		}
		actor = writer.Actor
	case conversations.CommentStateInput:
		sent = body
		var err error
		if actor, err = correctionActorOf(ctx, q, caller.Actor, caller.Human, body.Actor, ""); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("PUT /api/v2/comments/{id}/state: the state body was decoded for state %s, which no state of a comment is", step.Decoded.Members["state"])
	}
	comment, err := s.LoadComment(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if unchanged, err := conversations.CommentStateUnchanged(ctx, q, comment, sent, actor); err != nil || unchanged {
		return nil, err
	}
	if err := conversations.CommentStateRefusal(comment, sent.State); err != nil {
		return nil, err
	}
	_, open, err := core.OwnerStatus(ctx, core.OwnerOf(comment.IssueKey, comment.ArtifactID), core.PooledOwnerRead(q), core.ReadsDeleted)
	if err != nil {
		return nil, err
	}
	if err := core.RefuseClosed(open, core.RefusedWhenClosed); err != nil {
		return nil, err
	}
	if sent.State == "open" {
		if err := conversations.ReopenRefusal(comment); err != nil {
			return nil, err
		}
	}
	if _, err := s.CommentArtifactName(ctx, q, comment); err != nil {
		return core.MissingRowAtCall(err, core.AnchorDocumentAtCall())
	}
	switch sent.State {
	case "open":
		return s.threadMarkAtCall(ctx, q, comment)
	case "resolved":
		if comment.Anchor != nil {
			return core.ProjectMarkAtCall(), nil
		}
		return nil, nil
	case "accepted", "rejected":
		action := "accept"
		if sent.State == "rejected" {
			action = "reject"
		}
		artifact, err := conversations.SuggestionActionRefusal(ctx, q, comment, action)
		if err != nil {
			return nil, err
		}
		switch {
		case comment.Anchor == nil:
			return nil, nil
		case action == "accept":
			if _, err := core.PlanDocumentWriteRefusal(ctx, q, caller.Writing(actor), artifact); err != nil {
				return nil, err
			}
			return core.RuleAtCallOf(apicode.AnchorOrphaned,
				"the suggestion's replacement is applied to the live document, which only the call itself writes"), nil
		}
		if plan, err := judgePlanSuggestionRemoval(ctx, q, caller.Writing(actor), artifact); err != nil || plan != nil {
			return plan, err
		}
		return core.RuleAtCallOf(apicode.AnchorOrphaned,
			"the suggestion's mark is taken out of the live document, which only the call itself writes"), nil
	}
	return nil, fmt.Errorf("PUT /api/v2/comments/{id}/state: the decoder took the state %q, which no arm of a comment's state is", sent.State)
}

func (s *server) threadMarkAtCall(ctx context.Context, q core.Queryer, comment model.Comment) (*core.RuleAtCall, error) {
	if comment.Anchor == nil {
		if comment.ReplyTo == nil {
			return nil, nil
		}
		root, err := s.LoadComment(ctx, q, *comment.ReplyTo)
		if err != nil || root.Anchor == nil {
			return nil, err
		}
	}
	return core.ProjectMarkAtCall(), nil
}
