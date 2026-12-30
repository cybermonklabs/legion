package core

import (
	"context"

	"time"

	apiMoveContext "context"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/comments", (*Server).judgeIssueComment)
	_ = DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/comments", (*Server).judgeDocumentComment)
)

func (s *Server) judgeIssueComment(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	return s.judgeComment(ctx, q, caller, step, IssueOwner(step.Path.PathValue("key")))
}

func (s *Server) judgeDocumentComment(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	_, owner, err := s.DocumentOwnerOf(ctx, q, step.Path.PathValue("id"), ApiV2, RefusesDeleted)
	if err != nil {
		return nil, err
	}
	return s.judgeComment(ctx, q, caller, step, owner)
}

func (s *Server) judgeComment(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep, owner Owner) (*RuleAtCall, error) {
	input := step.Decoded.Body.(CommentInput)
	input.Body = pmdoc.LineFeeds(input.Body)
	writer, err := IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Visibility != "" {
		if _, err := graphstore.VisibilityFor(input.Visibility, caller.Actor); err != nil {
			return nil, err
		}
	}
	prose := step.MemberSent("body")
	if prose {
		if err := commentBodyRefusal(input); err != nil {
			return nil, err
		}
		if err := BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
			return nil, err
		}
	}
	if err := ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return nil, err
	}
	_, parties, err := ValidateCommentMentions(input, pmdoc.ReadBodyReferences(input.Body, s.Deps.Origins))
	if err != nil {
		return nil, err
	}
	if err := OpenOwnerRefusal(ctx, q, owner, commentClosedWrite(input)); err != nil {
		return nil, err
	}
	thread, _, err := s.normalizeCommentThreadTarget(ctx, q, writer.Actor, owner, input)
	if err != nil {
		return nil, err
	}
	if err := commentTurnRefusal(input, thread.AskID != nil); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, owner, input.Anchor, input.Suggestion != nil)
	}
	people, err := VisiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, parties.People, parties.explicit)
	if err != nil {
		return nil, err
	}
	if root := thread.ReplyRoot; root != nil {
		if replyReopensRoot(*root) {
			if _, err := s.CommentArtifactName(ctx, q, *root); err != nil {
				return MissingRowAtCall(err, AnchorDocumentAtCall())
			}
		}
		if root.Anchor != nil {
			return ProjectMarkAtCall(), nil
		}
	}
	if prose {
		index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, CommentRowID())
		if err != nil {
			return nil, err
		}
		if _, err := refs.PlanItemIndex(index, refs.ItemComment, "", input.Body, s.Deps.Origins, time.Now(), nil, nil); err != nil {
			return nil, err
		}
	}
	unknown, err := inbox.UnknownExplicitMention(ctx, q, people, parties.explicit)
	if err != nil {
		return nil, err
	}
	return nil, personMentionRefusal(unknown)
}

func ProjectMarkAtCall() *RuleAtCall {
	return RuleAtCallOf(apicode.CapExceededTooLarge,
		"the thread's margin record is projected into the live document, which only the call itself writes")
}

func AnchorDocumentAtCall() *RuleAtCall {
	return RuleAtCallOf(apicode.NotFound,
		"the document the comment's anchor names has no row the check finds, and only the call's own read says whether it stands")
}

func (s *Server) anchorAtCall(ctx context.Context, q Queryer, owner Owner, anchor *model.AnchorInput, suggestion bool) (*RuleAtCall, error) {
	if _, err := s.anchorDocument(ctx, q, owner, anchor); err != nil {
		return nil, err
	}
	const markFound = "the anchor's mark is found in the live document, which only the call itself reads"
	switch {
	case anchor.Quote != nil:
		return RuleAtCallOf(apicode.TargetNotFound,
			"the anchor's quote is marked in the live document, which only the call itself writes"), nil
	case suggestion:
		return RuleAtCallOf(apicode.AnchorMissing, markFound), nil
	}
	return RuleAtCallOf(apicode.AnchorMissing, markFound), nil
}

var (
	_ = DeclareCapabilityJudge("PATCH /api/v2/comments/{id}", func(apiMoveServer *Server, arg0 apiMoveContext.Context, arg1 Queryer, arg2 RuleCaller, arg3 RuleStep) (*RuleAtCall, error) {
		return (&(*apiMoveServer)).judgeCommentEdit(arg0, arg1, arg2, arg3)
	})
	_ = DeclareCapabilityJudge("DELETE /api/v2/comments/{id}", func(apiMoveServer *Server, arg0 apiMoveContext.Context, arg1 Queryer, arg2 RuleCaller, arg3 RuleStep) (*RuleAtCall, error) {
		return (&(*apiMoveServer)).judgeCommentDelete(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeCommentEdit(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(EditCommentInput)
	writer, err := CorrectionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, "")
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
	if _, err := s.CommentArtifactName(ctx, q, comment); err != nil {
		return MissingRowAtCall(err, AnchorDocumentAtCall())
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
	return s.ThreadMarkAtCall(ctx, q, comment)
}

func (s *Server) judgeCommentDelete(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input, _ := step.Decoded.Body.(ActorInput)
	writer, err := CorrectionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, "")
	if err != nil {
		return nil, err
	}
	comment, err := s.correctedComment(ctx, q, step.Path.PathValue("id"), writer, "delete")
	if err != nil {
		return nil, err
	}
	if _, err := s.CommentArtifactName(ctx, q, comment); err != nil {
		return MissingRowAtCall(err, AnchorDocumentAtCall())
	}
	if comment.Suggestion != nil && comment.Anchor != nil && comment.Suggestion.Accepted == nil {
		artifact, err := LoadArtifactRowByID(ctx, q, comment.Anchor.ArtifactID)
		if err != nil {
			return nil, err
		}
		if plan, err := JudgePlanSuggestionRemoval(ctx, q, caller.Writing(writer), artifact); err != nil || plan != nil {
			return plan, err
		}
		return RuleAtCallOf(apicode.InvalidOp,
			"the pending suggestion is rejected out of the live document, which only the call itself writes"), nil
	}
	return s.ThreadMarkAtCall(ctx, q, comment)
}

func (s *Server) correctedComment(ctx context.Context, q Queryer, id string, writer model.Actor, verb string) (model.Comment, error) {
	comment, err := s.LoadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, err
	}
	if _, _, err := OwnerStatus(ctx, OwnerOf(comment.IssueKey, comment.ArtifactID), PooledOwnerRead(q), ReadsDeleted); err != nil {
		return model.Comment{}, err
	}
	return comment, CommentCorrectionRefusal(comment, writer, verb)
}

func (s *Server) ThreadMarkAtCall(ctx context.Context, q Queryer, comment model.Comment) (*RuleAtCall, error) {
	if comment.Anchor == nil {
		if comment.ReplyTo == nil {
			return nil, nil
		}
		root, err := s.LoadComment(ctx, q, *comment.ReplyTo)
		if err != nil || root.Anchor == nil {
			return nil, err
		}
	}
	return ProjectMarkAtCall(), nil
}
