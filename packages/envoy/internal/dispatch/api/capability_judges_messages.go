package api

import (
	"cmp"
	"context"
	apiMoveContext "context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/agents/{session_id}/messages", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeAgentMessage(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("POST /api/v2/messages/{id}/replies", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeMessageReply(arg0, arg1, arg2, arg3)
	}, core.JudgeReadsTargets)
	_ = core.DeclareCapabilityJudge("PATCH /api/v2/messages/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeMessageEdit(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/messages/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeMessageDelete(arg0, arg1, arg2, arg3)
	})
)

func (s *server) judgeAgentMessage(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	actor, err := stepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(createAgentMessageInput)
	return core.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		if err := agentMessageRefusal(ctx, q, step.Path.PathValue("session_id"), input); err != nil {
			return nil, err
		}
		if parent := input.InReplyTo; parent != nil {
			if _, sees, err := core.ReadCallerRow(ctx, q, core.ProjectPathMessageForAPI, core.StepPath{"id": *parent}, caller.Viewer); err != nil || !sees {
				return nil, cmp.Or(err, core.ErrStepTargetUnreadable)
			}
		}
		session, err := core.RequestSessionID(step.Path)
		if err != nil {
			return nil, err
		}
		return s.JudgeCommentWrite(ctx, q, caller, core.SessionOwner(session), input.directPost().comment(), step.MemberSent("body"),
			&core.DirectPost{Actor: actor, Session: session})
	})
}

func (s *server) judgeMessageReply(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(messageReplyInput)
	query, _ := step.Decoded.Query.(messageRepliesV2Query)
	return core.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		reply, err := input.commentReply(ctx, q, step.Path.PathValue("id"))
		if err != nil {
			return nil, err
		}
		return s.judgeCommentReply(ctx, q, caller, step, reply, query.FollowUp)
	})
}

// judgeCommentReply judges answerCommentDelivery.
func (s *server) judgeCommentReply(
	ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, input commentReplyInput, followUp bool,
) (*core.RuleAtCall, error) {
	writer, err := core.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	actor, body := writer.Actor, input.Body != nil || !step.MemberSent("body")
	input.Body = core.LineFeedsOf(input.Body)
	if err := commentReplyRefusal(actor, input, body); err != nil {
		return nil, err
	}
	comment, err := s.LoadComment(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if comment.DeletedAt != nil {
		return nil, core.DeletedPostError(refs.ItemComment)
	}
	var planned error
	if input.Body != nil {
		if planned, err = s.plannedReplyRefusal(ctx, q, actor, comment, input); err != nil {
			return nil, err
		}
	}
	mentions, err := s.loadCommentMentions(ctx, q, []string{comment.ID})
	if err != nil {
		return nil, err
	}
	target, err := answeredTargetOf(ctx, mentions[comment.ID], input.Target)
	if err != nil {
		return nil, err
	}
	attempt, err := answeredAttempt(ctx, q, answeredAttemptSelect, comment.ID, target, input.Attempt)
	if err != nil {
		return nil, err
	}
	intentNamesActor, err := committedIntentNamesSession(ctx, q, attempt, actor.ID)
	if err != nil {
		return nil, err
	}
	if !attemptIsFor(core.Deref(attempt.SessionID), actor.ID) && !intentNamesActor {
		return core.RuleAtCallOf(apicode.ReplyForbidden,
			"the attempt names another session, and only the Envoy listener says whether this one holds the message's role or replaced that session"), nil
	}
	if intentNamesActor {
		attempt.SessionID = &actor.ID
	}
	if err := commandOutcomeRefusal(input.CommandOutcome != nil, comment, attempt, actor); err != nil {
		return nil, err
	}
	switch {
	case attempt.ReplyID != nil && followUp && body:
		answer, err := s.LoadComment(ctx, q, *attempt.ReplyID)
		if err != nil {
			return nil, err
		}
		if err := followUpRefusal(actor, answer, input); err != nil || planned == nil {
			return nil, err
		}
		if _, resent, err := resentFollowUp(ctx, q, answer, *input.Body, actor); err != nil || resent {
			return nil, err
		}
		return nil, planned
	case attempt.ReplyID == nil && input.Error == nil:
		return nil, planned
	}
	return nil, nil
}

// plannedReplyRefusal is what planCommentReply finds against a reply: the refusal it keeps until the
// attempt takes the reply, or the one it answers at once.
func (s *server) plannedReplyRefusal(ctx context.Context, q core.Queryer, actor model.Actor, comment model.Comment, input commentReplyInput) (kept, err error) {
	if _, err := s.ThreadHeadOf(ctx, q, core.CommentOwner(comment), comment); err != nil {
		return deferredRefusal(err)
	}
	if input.ReplyToBlock != nil {
		if _, _, err := s.PlanReplyBlock(ctx, q, actor, refs.ItemComment, comment.ID, *input.ReplyToBlock, "reply_to_block",
			apicode.InvalidComment, input.Quote, input.Occurrence); err != nil {
			return deferredRefusal(err)
		}
	}
	return nil, core.CommentIndexRefusal(*input.Body, s.Deps.Origins)
}

func (s *server) judgeMessageEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(editMessageInput)
	return core.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		return s.judgeCommentEditOf(ctx, q, caller, step, editCommentInput{Body: input.Body, Actor: input.Actor})
	})
}

func (s *server) judgeMessageDelete(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	return core.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		return s.judgeCommentDelete(ctx, q, caller, step)
	})
}
