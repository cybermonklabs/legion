package core

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
	if err := commentRespondsToInput(owner, input); err != nil {
		return nil, err
	}
	if input, err = commentUnderInput(owner, input); err != nil {
		return nil, err
	}
	reader := caller.Reader(ctx)
	if input, err = commentRespondsTo(ctx, q, reader, owner, input); err != nil {
		return nil, err
	}
	_, parties, err := ValidateCommentMentions(input, pmdoc.ReadBodyPartyReferences(input.Body, s.Deps.Origins))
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
	thread, _, err := s.normalizeCommentThreadTarget(ctx, q, writer.Actor, owner, input)
	if err != nil {
		return nil, err
	}
	if err := commentTurnRefusal(input, thread.AskID != nil); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, owner, input.Anchor, commentMarkKind(input))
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
	if prose {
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

func commentMarkKind(input CommentInput) docs.MarkKind {
	if input.Suggestion != nil {
		return docs.MarkSuggestion
	}
	return docs.MarkComment
}

func ProjectMarkAtCall() *RuleAtCall {
	return RuleAtCallOf(apicode.CapExceededTooLarge,
		"the thread's margin record is projected into the live document, which only the call itself writes")
}

func AnchorDocumentAtCall() *RuleAtCall {
	return RuleAtCallOf(apicode.NotFound,
		"the document the comment's anchor names has no row the check finds, and only the call's own read says whether it stands")
}

func (s *Server) anchorAtCall(ctx context.Context, q Queryer, owner Owner, anchor *model.AnchorInput, kind docs.MarkKind) (*RuleAtCall, error) {
	if _, err := s.anchorDocument(ctx, q, owner, anchor, kind); err != nil {
		return nil, err
	}
	switch {
	case anchor.SourceSnapshot != nil:
		if _, err := quoteSnapshotBytes(*anchor.SourceSnapshot); err != nil {
			return nil, err
		}
		return RuleAtCallOf(apicode.AnchorOrphaned,
			"the call itself verifies the quoted source snapshot against the live document"), nil
	case anchor.BlockRange != nil:
		return RuleAtCallOf(apicode.AnchorOrphaned,
			"the call itself verifies and marks the exact range in the live document"), nil
	case anchor.Quote != nil:
		return RuleAtCallOf(apicode.TargetNotFound,
			"the anchor's quote is marked in the live document, which only the call itself writes"), nil
	}
	return RuleAtCallOf(apicode.AnchorMissing,
		"the anchor's mark is found in the live document, which only the call itself reads"), nil
}
