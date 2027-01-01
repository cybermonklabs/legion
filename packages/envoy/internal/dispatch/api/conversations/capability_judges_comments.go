package conversations

import (
	"context"
	apicontext "context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"time"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/comments", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeIssueComment(ctx, q, caller, step)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/comments", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeDocumentComment(ctx, q, caller, step)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/agents/{session_id}/comments", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeDirectPost(ctx, q, caller, step)
	})
)

func (s *Server) judgeIssueComment(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	return s.judgeComment(ctx, q, caller, step, core.IssueOwner(step.Path.PathValue("key")))
}

func (s *Server) judgeDocumentComment(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	_, owner, err := s.DocumentOwnerOf(ctx, q, step.Path.PathValue("id"), core.ApiV2, core.RefusesDeleted)
	if err != nil {
		return nil, err
	}
	return s.judgeComment(ctx, q, caller, step, owner)
}

func (s *Server) judgeComment(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, owner core.Owner) (*core.RuleAtCall, error) {
	return conversationkit.Of(s.Server).JudgeCommentWrite(ctx, q, caller, owner, step.Decoded.Body.(core.CommentInput), step.MemberSent("body"), nil)
}

func (s *Server) judgeDirectPost(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	actor, err := requestkit.StepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	session, err := core.RequestSessionID(step.Path)
	if err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(directPostInput)
	if err := input.urgencyRefusal(); err != nil {
		return nil, err
	}
	return conversationkit.Of(s.Server).JudgeCommentWrite(ctx, q, caller, core.SessionOwner(session), input.Comment(), step.MemberSent("body"),
		&conversationkit.DirectPost{Actor: actor, Session: session})
}

func (s *Server) JudgeCommentEditOf(
	ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, input EditCommentInput,
) (*core.RuleAtCall, error) {
	if err := DirectPostWriteRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	writer, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, step.Decoded.SessionSent())
	if err != nil {
		return nil, err
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	prose := step.MemberSent("body")
	if prose {
		if err := EditCommentRefusal(input, false); err != nil {
			return nil, err
		}
	}
	comment, err := s.correctedComment(ctx, q, step.Path.PathValue("id"), writer, "edit")
	if err != nil {
		return nil, err
	}
	if _, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, q, comment); err != nil {
		return conversationkit.MissingRowAtCall(err, conversationkit.AnchorDocumentAtCall())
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
			return nil, CarriedBlocksRefusal(err)
		}
	}
	return requestkit.Of(s.Server).ThreadMarkAtCall(ctx, q, comment)
}

func (s *Server) JudgeCommentDelete(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if err := DirectPostWriteRefusal(ctx, q, step.Path.PathValue("id")); err != nil {
		return nil, err
	}
	input, _ := step.Decoded.Body.(core.ActorInput)
	writer, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, step.Decoded.SessionSent())
	if err != nil {
		return nil, err
	}
	comment, err := s.correctedComment(ctx, q, step.Path.PathValue("id"), writer, "delete")
	if err != nil {
		return nil, err
	}
	if _, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, q, comment); err != nil {
		return conversationkit.MissingRowAtCall(err, conversationkit.AnchorDocumentAtCall())
	}
	if comment.Suggestion != nil && comment.Anchor != nil && comment.Suggestion.Accepted == nil {
		artifact, err := core.LoadArtifactRowByID(ctx, q, comment.Anchor.ArtifactID)
		if err != nil {
			return nil, err
		}
		if plan, err := requestkit.JudgePlanSuggestionRemoval(ctx, q, caller.Writing(writer), artifact); err != nil || plan != nil {
			return plan, err
		}
		return core.RuleAtCallOf(apicode.InvalidOp,
			"the pending suggestion is rejected out of the live document, which only the call itself writes"), nil
	}
	return requestkit.Of(s.Server).ThreadMarkAtCall(ctx, q, comment)
}

func (s *Server) correctedComment(ctx context.Context, q core.Queryer, id string, writer model.Actor, verb string) (model.Comment, error) {
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, err
	}
	if _, _, err := core.OwnerStatus(ctx, core.OwnerOf(comment.IssueKey, comment.ArtifactID), core.PooledOwnerRead(q), core.ReadsDeleted); err != nil {
		return model.Comment{}, err
	}
	return comment, CommentCorrectionRefusal(ctx, comment, writer, verb)
}
