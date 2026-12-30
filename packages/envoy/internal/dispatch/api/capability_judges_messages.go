package api

import (
	"context"
	apiMoveContext "context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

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
	return s.JudgeMessageCreate(ctx, q, caller, actor, nil, input.messageTo(step.Path.PathValue("session_id")), step.MemberSent("body"))
}

func laterPostAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.RecoveryUnreadable, "this server does not read the message: only the call says whether a server that reads it answers")
}

func (s *server) judgeMessageReply(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(messageReplyInput)
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		if _, unnamed := core.SessionActorOf(ctx, q, caller.Actor, input.Actor); caller.Human || unnamed != nil || !errors.Is(err, core.ErrStepTargetUnreadable) {
			return nil, err
		}
		refusal, err := core.MissingMessageRefusal(ctx, q, step.Path.PathValue("id"), err)
		if errors.Is(refusal, core.ErrLaterPost) {
			return laterPostAtCall(), nil
		}
		if err == nil {
			err = refusal
		}
		return nil, err
	}
	writer, err := core.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	actor := writer.Actor
	body := input.Body != nil || input.Error == nil && !step.MemberSent("body")
	if err := deliveryReplyRefusal(actor, input.Attempt, body, input.Error != nil); err != nil {
		return nil, err
	}
	if input.Body != nil {
		if _, err := core.MessageBody(*input.Body, apicode.MessageInput); err != nil {
			return nil, err
		}
	}
	if err := replyInputRefusal(input, body); err != nil {
		return nil, err
	}
	message, err := s.deliveredMessage(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	target := core.MessageTarget(message.Target)
	asked := s.servedRole(target) != ""
	var by roleReplier
	if asked {
		// The caller's principal decides only for a session's successor, which the check asks nobody about.
		if by, err = s.messageReplier(ctx, q, actor, "", message.ID, input.Attempt); err != nil {
			return unansweredAtCall(err)
		}
	}
	if err := core.WithdrawnMessageRefusal(message.DeletedAt != nil); err != nil {
		return nil, err
	}
	var planned error
	if input.Body != nil {
		if input.InReplyToBlock != nil {
			_, _, err := s.PlanReplyBlock(ctx, q, actor, refs.ItemMessage, message.ID, *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence)
			if planned, err = deferredRefusal(err); err != nil {
				return nil, err
			}
		}
		if planned == nil {
			if err := core.MessageIndexRefusal(*input.Body, s.Deps.Origins); err != nil {
				return nil, err
			}
		}
	}
	attempt, storedEpoch, err := deliveryAttemptOf(ctx, q, deliveryAttemptSelect, message.ID, input.Attempt)
	if err != nil {
		return nil, err
	}
	if err := s.answerForRole(ctx, actor, by, func(now roleReplier) (superseded string, err error) {
		by = now
		epoch, _ := by.epochFor(target, attempt.SessionID, attempt.State, actor.ID, storedEpoch)
		return s.checkRole(ctx, q, target, epoch)
	}); err != nil {
		return unansweredAtCall(err)
	}
	intentNamesActor, err := pendingIntentNamesSession(ctx, q, message, attempt, input.Attempt, actor.ID)
	if err != nil {
		return nil, err
	}
	if !attemptIsFor(attempt.SessionID, actor.ID) && !intentNamesActor && !asked {
		return core.RuleAtCallOf(apicode.ReplyForbidden,
			"the attempt names another session, and only the Envoy listener says whether this one holds the message's role or replaced that session"), nil
	}
	if err := replierRefusal(attempt, actor, by.reply, target, intentNamesActor); err != nil {
		return nil, err
	}
	if intentNamesActor {
		attempt.SessionID = actor.ID
	}
	if err := commandOutcomeRefusal(input.CommandOutcome != nil, message, attempt, actor); err != nil {
		return nil, err
	}
	query, _ := step.Decoded.Query.(messageRepliesV2Query)
	switch {
	case attempt.ReplyID != nil:
		if err := followUpBlockRefusal(query.FollowUp, input.InReplyToBlock, message.ID); err != nil {
			return nil, err
		}
		answer, err := s.LoadMessage(ctx, q, messageIssueKey(message), *attempt.ReplyID)
		if err != nil {
			return nil, err
		}
		if err := commandOutcomeFollowUpRefusal(input.CommandOutcome != nil && query.FollowUp && body, answer, actor); err != nil {
			return nil, err
		}
		if body && query.FollowUp {
			return nil, core.WithdrawnMessageRefusal(answer.DeletedAt != nil)
		}
	case input.Error != nil:
	default:
		return nil, planned
	}
	return nil, nil
}

func (s *server) judgeMessageEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(editMessageInput)
	actor, err := correctionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, step.Decoded.SessionSent())
	if err != nil {
		return nil, err
	}
	bodySent := step.MemberSent("body")
	if bodySent {
		if input.Body, err = core.MessageBody(input.Body, apicode.InvalidMessage); err != nil {
			return nil, err
		}
	}
	message, err := s.LoadMessage(ctx, q, "", step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if err := messageCorrectionRefusal(message, actor, "edit", "edited"); err != nil || !bodySent {
		return nil, err
	}
	index, err := refs.ReadItemIndex(ctx, q, refs.ItemMessage, message.ID)
	if err != nil {
		return nil, err
	}
	_, err = refs.PlanItemIndex(index.Edited(), refs.ItemMessage, message.ID, input.Body, s.Deps.Origins, time.Time{}, nil, nil)
	return nil, err
}

func (s *server) judgeMessageDelete(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input, _ := step.Decoded.Body.(core.ActorInput)
	actor, err := correctionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, step.Decoded.SessionSent())
	if err != nil {
		return nil, err
	}
	message, err := s.LoadMessage(ctx, q, "", step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, messageCorrectionRefusal(message, actor, "delete", "deleted")
}
