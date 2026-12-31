package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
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
	return s.JudgeCommentWrite(ctx, q, caller, owner, step.Decoded.Body.(CommentInput), step.MemberSent("body"), nil)
}

// JudgeCommentWrite judges ValidateAndWriteComment. bodySent says whether the call's caller gave the
// body of the comment: a rule on a body left out of the check is the call's to run.
func (s *Server) JudgeCommentWrite(
	ctx context.Context, q Queryer, caller RuleCaller, owner Owner, input CommentInput, bodySent bool, direct *DirectPost,
) (*RuleAtCall, error) {
	actor := direct.author()
	if direct == nil {
		writer, err := IssueWriterOf(ctx, q, caller, input.Actor)
		if err != nil {
			return nil, err
		}
		actor = writer.Actor
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	if input.Visibility != "" {
		if _, err := graphstore.VisibilityFor(input.Visibility, caller.Actor); err != nil {
			return nil, err
		}
	}
	if bodySent {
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
	if err := commentRespondsToInput(owner, input); err != nil {
		return nil, err
	}
	input, err := commentUnderInput(owner, input)
	if err != nil {
		return nil, err
	}
	reader := caller.Reader(ctx)
	if input, err = commentRespondsTo(ctx, q, reader, owner, input); err != nil {
		return nil, err
	}
	if direct == nil && actor.Kind == "user" && !OnMessageRoute(ctx) {
		if err := addressReply(ctx, q, owner, &input); err != nil {
			return nil, err
		}
	}
	_, parties, err := ValidateCommentMentions(input, MentionedInBody(ctx, pmdoc.ReadBodyReferences(input.Body, s.Deps.Origins)))
	if direct != nil {
		_, parties, err = direct.mentions(input)
	}
	if err != nil {
		return nil, err
	}
	if err := OpenOwnerRefusal(ctx, q, owner, commentClosedWrite(input)); err != nil {
		return nil, err
	}
	_, responds, err := commentTreePlace(ctx, q, reader, owner, input)
	if err != nil {
		return nil, err
	}
	thread, _, err := s.normalizeCommentThreadTarget(ctx, q, actor, owner, input)
	if err != nil {
		return nil, err
	}
	if err := commentTurnRefusal(input, thread.AskID != nil); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, owner, input.Anchor, input.Suggestion != nil)
	}
	if _, err := treePlaceKey(ctx, q, Deref(owner.IssueKey), Deref(input.Under), input.After, responds,
		graphstore.KindComment, CommentRowID(), time.Now()); err != nil {
		return nil, err
	}
	people, err := VisiblePersonMentions(ctx, q, threads.Write{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, parties.People, parties.Explicit)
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
	if bodySent {
		index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, CommentRowID())
		if err != nil {
			return nil, err
		}
		if _, err := refs.PlanItemIndex(index, refs.ItemComment, "", input.Body, s.Deps.Origins, time.Now(), nil, nil); err != nil {
			return nil, err
		}
	}
	unknown, err := threads.UnknownExplicitMention(ctx, q, people, parties.Explicit)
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
