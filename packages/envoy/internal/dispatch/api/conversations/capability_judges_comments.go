package conversations

import (
	"context"
	apicontext "context"
	"time"

	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/threads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/comments", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeIssueComment(ctx, q, caller, step)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/comments", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeDocumentComment(ctx, q, caller, step)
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
	input := step.Decoded.Body.(core.CommentInput)
	input.Body = pmdoc.LineFeeds(input.Body)
	writer, err := issuekit.IssueWriterOf(ctx, q, caller, input.Actor)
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
		if err := conversationkit.CommentBodyRefusal(input); err != nil {
			return nil, err
		}
		if err := core.BlockBoundError(itemblocks.Check("body", input.Body)); err != nil {
			return nil, err
		}
	}
	if err := conversationkit.ReplyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return nil, err
	}
	if err := conversationkit.CommentRespondsToInput(owner, input); err != nil {
		return nil, err
	}
	if input, err = conversationkit.CommentUnderInput(owner, input); err != nil {
		return nil, err
	}
	reader := caller.Reader(ctx)
	if input, err = conversationkit.CommentRespondsTo(ctx, q, reader, owner, input); err != nil {
		return nil, err
	}
	_, parties, err := conversationkit.ValidateCommentMentions(input, pmdoc.ReadBodyPartyReferences(input.Body, s.Deps.Origins))
	if err != nil {
		return nil, err
	}
	if err := core.OpenOwnerRefusal(ctx, q, owner, conversationkit.CommentClosedWrite(input)); err != nil {
		return nil, err
	}
	_, responds, err := conversationkit.CommentTreePlace(ctx, q, reader, owner, input)
	if err != nil {
		return nil, err
	}
	thread, _, err := conversationkit.Of(s.Server).NormalizeCommentThreadTarget(ctx, q, writer.Actor, owner, input)
	if err != nil {
		return nil, err
	}
	if err := conversationkit.CommentTurnRefusal(input, thread.AskID != nil); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return conversationkit.Of(s.Server).AnchorAtCall(ctx, q, owner, input.Anchor, core.CommentMarkKind(input))
	}
	if _, err := conversationkit.TreePlaceKey(ctx, q, core.Deref(owner.IssueKey), core.Deref(input.Under), input.After, responds,
		graphstore.KindComment, conversationkit.CommentRowID(), time.Now()); err != nil {
		return nil, err
	}
	people, err := core.VisiblePersonMentions(ctx, q, threads.Write{IssueKey: owner.IssueKey, ArtifactID: owner.ArtifactID}, parties.People, parties.Explicit)
	if err != nil {
		return nil, err
	}
	if root := thread.ReplyRoot; root != nil {
		if conversationkit.ReplyReopensRoot(*root) {
			if _, err := conversationkit.Of(s.Server).CommentArtifactName(ctx, q, *root); err != nil {
				return apiaccess.MissingRowAtCall(err, AnchorDocumentAtCall())
			}
		}
		if root.Anchor != nil {
			return conversationkit.ProjectMarkAtCall(), nil
		}
	}
	if prose {
		index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, conversationkit.CommentRowID())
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

func AnchorDocumentAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.NotFound,
		"the document the comment's anchor names has no row the check finds, and only the call's own read says whether it stands")
}

func (s *Server) CorrectedComment(ctx context.Context, q core.Queryer, id string, writer model.Actor, verb string) (model.Comment, error) {
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, err
	}
	if _, _, err := core.OwnerStatus(ctx, core.OwnerOf(comment.IssueKey, comment.ArtifactID), core.PooledOwnerRead(q), core.ReadsDeleted); err != nil {
		return model.Comment{}, err
	}
	return comment, CommentCorrectionRefusal(comment, writer, verb)
}
