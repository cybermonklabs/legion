package api

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/comments", (*server).judgeIssueComment)
	_ = declareCapabilityJudge("POST /api/v2/artifacts/{id}/comments", (*server).judgeDocumentComment)
	_ = declareCapabilityJudge("PATCH /api/v2/comments/{id}", (*server).judgeCommentEdit)
	_ = declareCapabilityJudge("DELETE /api/v2/comments/{id}", (*server).judgeCommentDelete)
	_ = declareCapabilityJudge("PUT /api/v2/comments/{id}/state", (*server).judgeCommentState)
)

func (s *server) judgeIssueComment(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	return s.judgeComment(ctx, q, caller, step, issueOwner(step.path.PathValue("key")))
}

func (s *server) judgeDocumentComment(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	_, owner, err := s.documentOwnerOf(ctx, q, step.path.PathValue("id"), apiV2, refusesDeleted)
	if err != nil {
		return nil, err
	}
	return s.judgeComment(ctx, q, caller, step, owner)
}

func (s *server) judgeComment(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, owner owner) (*ruleAtCall, error) {
	input := step.decoded.body.(commentInput)
	input.Body = pmdoc.LineFeeds(input.Body)
	writer, err := issueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Visibility != "" {
		if _, err := graphstore.VisibilityFor(input.Visibility, caller.actor); err != nil {
			return nil, err
		}
	}
	prose := step.memberSent("body")
	if prose {
		if err := commentBodyRefusal(input); err != nil {
			return nil, err
		}
		if err := blockBoundError(itemblocks.Check("body", input.Body)); err != nil {
			return nil, err
		}
	}
	if err := replyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return nil, err
	}
	_, parties, err := validateCommentMentions(input, pmdoc.ReadBodyReferences(input.Body, s.deps.Origins))
	if err != nil {
		return nil, err
	}
	if err := openOwnerRefusal(ctx, q, owner, commentClosedWrite(input)); err != nil {
		return nil, err
	}
	thread, _, err := s.normalizeCommentThreadTarget(ctx, q, writer.actor, owner, input)
	if err != nil {
		return nil, err
	}
	if err := commentTurnRefusal(input, thread.AskID != nil); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, owner, input.Anchor, input.Suggestion != nil)
	}
	people, err := visiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, parties.people, parties.explicit)
	if err != nil {
		return nil, err
	}
	if root := thread.ReplyRoot; root != nil {
		if replyReopensRoot(*root) {
			if _, err := s.commentArtifactName(ctx, q, *root); err != nil {
				return missingRowAtCall(err, anchorDocumentAtCall())
			}
		}
		if root.Anchor != nil {
			return projectMarkAtCall(), nil
		}
	}
	if prose {
		index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, commentRowID())
		if err != nil {
			return nil, err
		}
		if _, err := refs.PlanItemIndex(index, refs.ItemComment, "", input.Body, s.deps.Origins, time.Now(), nil, nil); err != nil {
			return nil, err
		}
	}
	unknown, err := inbox.UnknownExplicitMention(ctx, q, people, parties.explicit)
	if err != nil {
		return nil, err
	}
	return nil, personMentionRefusal(unknown)
}

func (s *server) judgeCommentEdit(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(editCommentInput)
	writer, err := correctionActorOf(ctx, q, caller.actor, caller.human, input.Actor, "")
	if err != nil {
		return nil, err
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	prose := step.memberSent("body")
	if prose {
		if err := editCommentRefusal(input, false); err != nil {
			return nil, err
		}
	}
	comment, err := s.correctedComment(ctx, q, step.path.PathValue("id"), writer, "edit")
	if err != nil {
		return nil, err
	}
	if _, err := s.commentArtifactName(ctx, q, comment); err != nil {
		return missingRowAtCall(err, anchorDocumentAtCall())
	}
	if prose {
		index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, comment.ID)
		if err != nil {
			return nil, err
		}
		if _, err := refs.PlanItemIndex(index.Edited(), refs.ItemComment, comment.ID, input.Body, s.deps.Origins, time.Now(), nil, input.carriedEdit()); err != nil {
			return nil, carriedBlocksRefusal(err)
		}
	}
	return s.threadMarkAtCall(ctx, q, comment)
}

func (s *server) judgeCommentDelete(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input, _ := step.decoded.body.(actorInput)
	writer, err := correctionActorOf(ctx, q, caller.actor, caller.human, input.Actor, "")
	if err != nil {
		return nil, err
	}
	comment, err := s.correctedComment(ctx, q, step.path.PathValue("id"), writer, "delete")
	if err != nil {
		return nil, err
	}
	if _, err := s.commentArtifactName(ctx, q, comment); err != nil {
		return missingRowAtCall(err, anchorDocumentAtCall())
	}
	if comment.Suggestion != nil && comment.Anchor != nil && comment.Suggestion.Accepted == nil {
		artifact, err := loadArtifactRowByID(ctx, q, comment.Anchor.ArtifactID)
		if err != nil {
			return nil, err
		}
		if plan, err := judgePlanSuggestionRemoval(ctx, q, caller.writing(writer), artifact); err != nil || plan != nil {
			return plan, err
		}
		return ruleAtCallOf(apicode.InvalidOp,
			"the pending suggestion is rejected out of the live document, which only the call itself writes"), nil
	}
	return s.threadMarkAtCall(ctx, q, comment)
}

func (s *server) correctedComment(ctx context.Context, q queryer, id string, writer model.Actor, verb string) (model.Comment, error) {
	comment, err := s.loadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, err
	}
	if _, _, err := ownerStatus(ctx, ownerOf(comment.IssueKey, comment.ArtifactID), pooledOwnerRead(q), readsDeleted); err != nil {
		return model.Comment{}, err
	}
	return comment, commentCorrectionRefusal(comment, writer, verb)
}

func (s *server) judgeCommentState(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	var sent commentStateInput
	var actor model.Actor
	switch body := step.decoded.body.(type) {
	case resolveCommentStateInput:
		sent = commentStateInput(body)
		writer, err := issueWriterOf(ctx, q, caller, body.Actor)
		if err != nil {
			return nil, err
		}
		actor = writer.actor
	case commentStateInput:
		sent = body
		var err error
		if actor, err = correctionActorOf(ctx, q, caller.actor, caller.human, body.Actor, ""); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("PUT /api/v2/comments/{id}/state: the state body was decoded for state %s, which no state of a comment is", step.decoded.members["state"])
	}
	comment, err := s.loadComment(ctx, q, step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if commentStateUnchanged(comment, sent, actor) {
		return nil, nil
	}
	if err := commentStateRefusal(comment, sent.State); err != nil {
		return nil, err
	}
	_, open, err := ownerStatus(ctx, ownerOf(comment.IssueKey, comment.ArtifactID), pooledOwnerRead(q), readsDeleted)
	if err != nil {
		return nil, err
	}
	if err := refuseClosed(open, refusedWhenClosed); err != nil {
		return nil, err
	}
	if sent.State == "open" {
		if err := reopenRefusal(comment); err != nil {
			return nil, err
		}
	}
	if _, err := s.commentArtifactName(ctx, q, comment); err != nil {
		return missingRowAtCall(err, anchorDocumentAtCall())
	}
	switch sent.State {
	case "open":
		return s.threadMarkAtCall(ctx, q, comment)
	case "resolved":
		if comment.Anchor != nil {
			return projectMarkAtCall(), nil
		}
		return nil, nil
	case "accepted", "rejected":
		action := "accept"
		if sent.State == "rejected" {
			action = "reject"
		}
		artifact, err := suggestionActionRefusal(ctx, q, comment, action)
		if err != nil {
			return nil, err
		}
		switch {
		case comment.Anchor == nil:
			return nil, nil
		case action == "accept":
			if _, err := planDocumentWriteRefusal(ctx, q, caller.writing(actor), artifact); err != nil {
				return nil, err
			}
			return ruleAtCallOf(apicode.AnchorOrphaned,
				"the suggestion's replacement is applied to the live document, which only the call itself writes"), nil
		}
		if plan, err := judgePlanSuggestionRemoval(ctx, q, caller.writing(actor), artifact); err != nil || plan != nil {
			return plan, err
		}
		return ruleAtCallOf(apicode.AnchorOrphaned,
			"the suggestion's mark is taken out of the live document, which only the call itself writes"), nil
	}
	return nil, fmt.Errorf("PUT /api/v2/comments/{id}/state: the decoder took the state %q, which no arm of a comment's state is", sent.State)
}

func (s *server) threadMarkAtCall(ctx context.Context, q queryer, comment model.Comment) (*ruleAtCall, error) {
	if comment.Anchor == nil {
		if comment.ReplyTo == nil {
			return nil, nil
		}
		root, err := s.loadComment(ctx, q, *comment.ReplyTo)
		if err != nil || root.Anchor == nil {
			return nil, err
		}
	}
	return projectMarkAtCall(), nil
}

func projectMarkAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.CapExceededTooLarge,
		"the thread's margin record is projected into the live document, which only the call itself writes")
}

func anchorDocumentAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.NotFound,
		"the document the comment's anchor names has no row the check finds, and only the call's own read says whether it stands")
}

func (s *server) anchorAtCall(ctx context.Context, q queryer, owner owner, anchor *model.AnchorInput, suggestion bool) (*ruleAtCall, error) {
	if _, err := s.anchorDocument(ctx, q, owner, anchor); err != nil {
		return nil, err
	}
	const markFound = "the anchor's mark is found in the live document, which only the call itself reads"
	switch {
	case anchor.Quote != nil:
		return ruleAtCallOf(apicode.TargetNotFound,
			"the anchor's quote is marked in the live document, which only the call itself writes"), nil
	case suggestion:
		return ruleAtCallOf(apicode.AnchorMissing, markFound), nil
	}
	return ruleAtCallOf(apicode.AnchorMissing, markFound), nil
}
