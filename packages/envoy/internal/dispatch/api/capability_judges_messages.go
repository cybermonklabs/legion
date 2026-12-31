package api

import (
	"context"
	apiMoveContext "context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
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
	input := step.Decoded.Body.(conversations.CreateAgentMessageInput)
	return s.JudgeMessageCreate(ctx, q, caller, actor, nil, input.MessageTo(step.Path.PathValue("session_id")), step.MemberSent("body"))
}

func laterPostAtCall() *core.RuleAtCall {
	return core.RuleAtCallOf(apicode.RecoveryUnreadable, "this server does not read the message: only the call says whether a server that reads it answers")
}

func (s *server) questionOfReply(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep, named *model.Actor) (*conversations.DefinitionQuestion, *core.RuleAtCall, error) {
	unreadable := s.stepTargetsReadable(ctx, q, caller, step)
	if unreadable == nil {
		return nil, nil, nil
	}
	actor, unnamed := core.SessionActorOf(ctx, q, caller.Actor, named)
	if caller.Human || unnamed != nil || !errors.Is(unreadable, core.ErrStepTargetUnreadable) {
		return nil, nil, unreadable
	}
	id := step.Path.PathValue("id")
	asked, err := (&conversations.Server{Server: s.Server}).DefinitionQuestionOf(ctx, q, id)
	if err != nil {
		return nil, nil, err
	}
	if asked != nil && asked.Asks(actor.ID) {
		return asked, nil, nil
	}
	refusal, err := core.MissingMessageRefusal(ctx, q, id, unreadable)
	if errors.Is(refusal, core.ErrLaterPost) {
		return nil, laterPostAtCall(), nil
	}
	if err == nil {
		err = refusal
	}
	return nil, nil, err
}

func (s *server) judgeMessageReply(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(conversations.MessageReplyInput)
	asked, atCall, err := s.questionOfReply(ctx, q, caller, step, input.Actor)
	if atCall != nil || err != nil {
		return atCall, err
	}
	writer, err := core.IssueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	actor := writer.Actor
	body := input.Body != nil || input.Error == nil && !step.MemberSent("body")
	if err := conversations.DeliveryReplyRefusal(actor, input.Attempt, body, input.Error != nil); err != nil {
		return nil, err
	}
	if input.Body != nil {
		text, err := core.MessageBody(*input.Body, apicode.MessageInput)
		if err != nil {
			return nil, err
		}
		input.Body = &text
	}
	input.Error = core.LineFeedsOf(input.Error)
	if err := conversations.ReplyInputRefusal(input, body); err != nil {
		return nil, err
	}
	if asked != nil {
		return nil, asked.LateRefusal()
	}
	message, err := (&conversations.Server{Server: s.Server}).DeliveredMessage(ctx, q, step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if err := conversations.DeletedMessageReplyRefusal(ctx, q, message, input); err != nil {
		return nil, err
	}
	var planned error
	if input.Body != nil && message.DeletedAt == nil {
		if input.InReplyToBlock != nil {
			_, _, err := s.PlanReplyBlock(ctx, q, actor, core.AnsweredMessage(message.ID), *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence)
			if planned, err = conversations.DeferredRefusal(err); err != nil {
				return nil, err
			}
		}
		if planned == nil {
			if err := core.MessageIndexRefusal(*input.Body, s.Deps.Origins); err != nil {
				return nil, err
			}
		}
	}
	attempt, err := conversations.DeliveryAttemptOf(ctx, q, conversations.DeliveryAttemptSelect, message.ID, input.Attempt)
	if err != nil {
		return nil, err
	}
	intentNamesActor, err := conversations.PendingIntentNamesSession(ctx, q, message, attempt, input.Attempt, actor.ID)
	if err != nil {
		return nil, err
	}
	if !conversations.AttemptIsFor(attempt.SessionID, actor.ID) && !intentNamesActor {
		return core.RuleAtCallOf(apicode.ReplyForbidden,
			"the attempt names another session, and only the Envoy listener says whether this one holds the message's role or replaced that session"), nil
	}
	if err := conversations.ReplierRefusal(attempt, actor, conversations.RoleHolderReply{}, core.MessageTarget(message.Target), intentNamesActor); err != nil {
		return nil, err
	}
	if intentNamesActor {
		attempt.SessionID = actor.ID
	}
	if err := conversations.CommandOutcomeRefusal(input.CommandOutcome != nil, message, attempt, actor); err != nil {
		return nil, err
	}
	query, _ := step.Decoded.Query.(conversations.MessageRepliesV2Query)
	switch {
	case attempt.ReplyID != nil:
		if err := conversations.FollowUpBlockRefusal(query.FollowUp, input.InReplyToBlock, message.ID); err != nil {
			return nil, err
		}
		answer, err := s.LoadMessage(ctx, q, conversations.MessageIssueKey(message), *attempt.ReplyID)
		if err != nil {
			return nil, err
		}
		if err := conversations.CommandOutcomeFollowUpRefusal(input.CommandOutcome != nil && query.FollowUp && body, answer, actor); err != nil {
			return nil, err
		}
		if body && query.FollowUp {
			if input.Body != nil {
				if _, err := conversations.PostedUnderAnswer(ctx, q, answer, actor, *input.Body); !errors.Is(err, pgx.ErrNoRows) {
					return nil, err
				}
			}
			return nil, core.WithdrawnMessageRefusal(message.DeletedAt != nil || answer.DeletedAt != nil)
		}
	case input.Error != nil:
	default:
		return nil, planned
	}
	return nil, nil
}

func (s *server) judgeMessageEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(conversations.EditMessageInput)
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
	if err := conversations.MessageCorrectionRefusal(message, actor, "edit", "edited"); err != nil || !bodySent {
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
	return nil, conversations.MessageCorrectionRefusal(message, actor, "delete", "deleted")
}
