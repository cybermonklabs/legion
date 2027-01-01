package conversationkit

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// JudgeCommentWrite judges ValidateAndWriteComment. bodySent says whether the call's caller gave the
// body of the comment: a rule on a body left out of the check is the call's to run.
func (s *Server) JudgeCommentWrite(
	ctx context.Context, q core.Queryer, caller core.RuleCaller, owner core.Owner, input core.CommentInput, bodySent bool, direct *DirectPost,
) (*core.RuleAtCall, error) {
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
		if err := core.BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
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
	_, parties, err := ValidateCommentMentions(input, MentionedInBody(ctx, pmdoc.ReadBodyPartyReferences(input.Body, s.Deps.Origins)))
	if direct != nil {
		_, parties, err = direct.mentions(input)
	}
	if err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, owner, commentClosedWrite(input)); err != nil {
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
		return s.AnchorAtCall(ctx, q, owner, input.Anchor, core.CommentMarkKind(input))
	}
	if _, err := treePlaceKey(ctx, q, core.Deref(owner.IssueKey), core.Deref(input.Under), input.After, responds,
		graphstore.KindComment, CommentRowID(), time.Now()); err != nil {
		return nil, err
	}
	people, err := core.VisiblePersonMentions(ctx, q, threads.Write{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, parties.People, parties.Explicit)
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
	return nil, core.PersonMentionRefusal(unknown)
}

func ProjectMarkAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.CapExceededTooLarge,
		"the thread's margin record is projected into the live document, which only the call itself writes")
}

func AnchorDocumentAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.NotFound,
		"the document the comment's anchor names has no row the check finds, and only the call's own read says whether it stands")
}

func (s *Server) AnchorAtCall(ctx context.Context, q core.Queryer, owner core.Owner, anchor *model.AnchorInput, kind docs.MarkKind) (*core.RuleAtCall, error) {
	if _, err := s.anchorDocument(ctx, q, owner, anchor, kind); err != nil {
		return nil, err
	}
	switch {
	case anchor.SourceSnapshot != nil:
		if _, err := core.QuoteSnapshotBytes(*anchor.SourceSnapshot); err != nil {
			return nil, err
		}
		return core.RuleAtCallOf(apicode.AnchorOrphaned,
			"the call itself verifies the quoted source snapshot against the live document"), nil
	case anchor.BlockRange != nil:
		return core.RuleAtCallOf(apicode.AnchorOrphaned,
			"the call itself verifies and marks the exact range in the live document"), nil
	case anchor.Quote != nil:
		return core.RuleAtCallOf(apicode.TargetNotFound,
			"the anchor's quote is marked in the live document, which only the call itself writes"), nil
	}
	return core.RuleAtCallOf(apicode.AnchorMissing,
		"the anchor's mark is found in the live document, which only the call itself reads"), nil
}
