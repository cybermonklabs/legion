package conversationkit

import (
	"cmp"
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func askReplyTurn(actor model.Actor, requested *string) string {
	if actor.Kind == "user" {
		return "agent"
	}
	if requested != nil {
		return *requested
	}
	return "human"
}

type CommentThreadTarget struct {
	ReplyTo          *string
	Answers          *string
	AskID            *string
	ReplyRoot        *model.Comment
	AskQuestion      string
	AskState         string
	AskOpen          bool
	AskMoved         bool
	AskChangedTo     string
	AskAuthorSession *string
	ReplyBlock       *core.NamedBlock
	Under            *underPlace
}

func (t CommentThreadTarget) openAsk() bool {
	return t.AskID != nil && t.AskOpen
}

func (t CommentThreadTarget) ReplyTurn(actor model.Actor, requested *string) *string {
	if !t.openAsk() {
		return nil
	}
	return new(askReplyTurn(actor, requested))
}

func (t CommentThreadTarget) WaitingOnAfter(turn *string) string {
	switch {
	case !t.openAsk():
		return ""
	case t.AskMoved:
		return "agent"
	default:
		return *turn
	}
}

func (t CommentThreadTarget) EventThread(waitingOn string) CommentEventThread {
	thread := CommentEventThread{AskQuestion: t.AskQuestion, AskState: t.AskState, AskWaitingOn: waitingOn}
	if t.ReplyTo != nil {
		thread.ThreadRootID = *t.ReplyTo
	}
	return thread
}

func (s *Server) normalizeCommentThreadTarget(
	ctx context.Context,
	q core.Queryer,
	who model.Actor,
	owner core.Owner,
	input core.CommentInput,
) (CommentThreadTarget, refs.ItemRepair, error) {
	if input.ReplyTo != nil && input.AskID != nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "reply_to and ask_id cannot both be set")
	}
	if input.Anchor != nil && (input.ReplyTo != nil || input.AskID != nil) {
		return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "replies cannot carry anchors")
	}
	if input.Suggestion != nil && (input.ReplyTo != nil || input.AskID != nil) {
		return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "replies cannot carry suggestions")
	}
	if input.ReplyToBlock != nil && input.ReplyTo == nil && input.AskID == nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment,
			"reply_to_block requires reply_to, the comment whose block it names, or ask_id, the ask whose part it names")
	}
	if input.ReplyTo != nil {
		if strings.TrimSpace(*input.ReplyTo) == "" {
			return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "reply_to must be a full comment id")
		}
		if !isRowID(*input.ReplyTo) {
			return CommentThreadTarget{}, refs.ItemRepair{}, core.Errorf(apicode.InvalidComment, "reply_to must be a full comment id")
		}
		parent, err := s.loadOwnedComment(ctx, q, owner, *input.ReplyTo)
		if err != nil {
			return CommentThreadTarget{}, refs.ItemRepair{}, err
		}
		if owner.SessionID != nil {
			if sees, err := s.SeesNamedDirectPost(ctx, q, parent.ID); err != nil || !sees {
				return CommentThreadTarget{}, refs.ItemRepair{}, cmp.Or(err, error(core.ErrReplyOutsideOwner))
			}
		}
		if parent.DeletedAt != nil {
			return CommentThreadTarget{}, refs.ItemRepair{}, core.DeletedPostError(refs.ItemComment)
		}
		target, err := s.ThreadHeadOf(ctx, q, owner, parent)
		if err == nil {
			err = target.refuseChangedAsk()
		}
		if err != nil || input.ReplyToBlock == nil {
			return target, refs.ItemRepair{}, err
		}
		repair, block, err := s.namedReplyBlock(ctx, q, who, AnsweredComment(parent), *input.ReplyToBlock, input.Quote, input.Occurrence)
		if err != nil {
			return CommentThreadTarget{}, refs.ItemRepair{}, err
		}
		target.ReplyBlock = block
		return target, repair, nil
	}
	if input.AskID == nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, nil
	}
	askID, valid := asks.IDOf(*input.AskID)
	if !valid {
		return CommentThreadTarget{}, refs.ItemRepair{}, s.askIDInputForOwner(ctx, q, who, owner)
	}
	target, err := s.DescribeAsk(ctx, q, owner, &askID)
	if err == nil {
		err = target.refuseChangedAsk()
	}
	if err != nil || input.ReplyToBlock == nil {
		return target, refs.ItemRepair{}, err
	}
	repair, block, err := s.namedReplyBlock(ctx, q, who, AnsweredAsk(askID), *input.ReplyToBlock, input.Quote, input.Occurrence)
	if err != nil {
		return CommentThreadTarget{}, refs.ItemRepair{}, err
	}
	target.ReplyBlock = block
	return target, repair, nil
}

func (t CommentThreadTarget) refuseChangedAsk() error {
	if t.AskChangedTo == "" {
		return nil
	}
	return core.Errorf(apicode.PostDeleted, "the ask %s became %s by a change of its kind and takes no reply: write to %[2]s", *t.AskID, t.AskChangedTo)
}

func (s *Server) namedReplyBlock(
	ctx context.Context, q core.Queryer, who model.Actor, post AnsweredPost, blockID string,
	quote *string, occurrence *int,
) (refs.ItemRepair, *core.NamedBlock, error) {
	return s.PlanReplyBlock(ctx, q, who, post, blockID, "reply_to_block", apicode.InvalidComment, quote, occurrence)
}

func (s *Server) ThreadHeadOf(
	ctx context.Context, q core.Queryer, owner core.Owner, from model.Comment,
) (CommentThreadTarget, error) {
	target, err := s.threadHeadFrom(ctx, q, owner, from)
	if err != nil {
		return CommentThreadTarget{}, err
	}
	target.Answers = &from.ID
	return target, nil
}

func (s *Server) threadHeadFrom(
	ctx context.Context, q core.Queryer, owner core.Owner, from model.Comment,
) (CommentThreadTarget, error) {
	root := from
	for depth := 1; ; depth++ {
		if root.AskID != nil {
			return s.DescribeAsk(ctx, q, owner, root.AskID)
		}
		if root.ReplyTo == nil {
			return CommentThreadTarget{ReplyTo: &root.ID, ReplyRoot: &root}, nil
		}
		if depth >= core.ParentDepthCap {
			return CommentThreadTarget{}, core.ErrReplyOutsideOwner
		}
		next, err := s.loadOwnedComment(ctx, q, owner, *root.ReplyTo)
		if err != nil {
			return CommentThreadTarget{}, err
		}
		root = next
	}
}

func (s *Server) DescribeAsk(
	ctx context.Context, q core.Queryer, owner core.Owner, askID *string,
) (CommentThreadTarget, error) {
	facts, err := asks.FactsUnchecked(ctx, q, *askID)
	on := store.OwnerOf(owner.IssueKey, owner.ArtifactID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && (on == nil || facts.Owner() != *on) {
		return CommentThreadTarget{}, core.Errorf(apicode.InvalidComment, "ask_id must identify an ask on this owner")
	}
	if err != nil {
		return CommentThreadTarget{}, err
	}
	target := CommentThreadTarget{
		AskID: askID, AskQuestion: facts.Question, AskState: facts.State, AskOpen: facts.RowOpen, AskMoved: facts.Moved,
		AskAuthorSession: facts.Session,
	}
	if !facts.RowOpen && facts.IssueKey != nil {
		if target.AskChangedTo, err = asks.ChangedTo(ctx, q, *askID, *facts.IssueKey); err != nil {
			return CommentThreadTarget{}, err
		}
	}
	return target, nil
}
