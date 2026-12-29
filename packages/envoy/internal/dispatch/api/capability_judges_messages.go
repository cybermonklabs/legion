package api

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/messages", (*server).judgeIssueMessage)
	_ = declareCapabilityJudge("POST /api/v2/agents/{session_id}/messages", (*server).judgeAgentMessage)
	_ = declareCapabilityJudge("POST /api/v2/messages/{id}/replies", (*server).judgeMessageReply, judgeReadsTargets)
	_ = declareCapabilityJudge("PATCH /api/v2/messages/{id}", (*server).judgeMessageEdit)
	_ = declareCapabilityJudge("DELETE /api/v2/messages/{id}", (*server).judgeMessageDelete)
)

func (s *server) judgeIssueMessage(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createMessageInput)
	actor := caller.actor
	if !caller.human {
		var err error
		if actor, err = sessionActorOf(ctx, q, caller.actor, input.Actor); err != nil {
			return nil, err
		}
	}
	key := step.path.PathValue("key")
	return s.judgeMessageCreate(ctx, q, caller, actor, &key, input, step.memberSent("body"))
}

func (s *server) judgeAgentMessage(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	actor, err := stepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	input := step.decoded.body.(createAgentMessageInput)
	return s.judgeMessageCreate(ctx, q, caller, actor, nil, input.messageTo(step.path.PathValue("session_id")), step.memberSent("body"))
}

func (s *server) judgeMessageCreate(ctx context.Context, q queryer, caller ruleCaller, actor model.Actor, issueKey *string, input createMessageInput, bodySent bool) (*ruleAtCall, error) {
	if bodySent {
		body, err := messageBody(input.Body, apicode.InvalidMessage)
		if err != nil {
			return nil, err
		}
		input.Body = body
	}
	if _, err := validateMessageRouting(&input); err != nil {
		return nil, err
	}
	parent, err := loadMessageReplyParent(ctx, q, issueKey, input.Target, input.InReplyTo)
	if err != nil {
		return nil, err
	}
	if parent.ID != "" {
		if err := originalReferenceReadable(ctx, q, caller, projectPathMessage, stepPath{"id": parent.ID}); err != nil {
			return nil, err
		}
	}
	if err := withdrawnMessageRefusal(parent.Deleted); err != nil {
		return nil, err
	}
	if input.InReplyToBlock != nil {
		if _, _, err := s.planReplyBlock(ctx, q, actor, refs.ItemMessage, parent.ID, *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence); err != nil {
			return nil, err
		}
	}
	if bodySent {
		if issueKey == nil && input.InReplyTo == nil {
			if _, err := refs.PlanNewItemIndex(refs.ItemMessage, input.Body, s.deps.Origins, nil); err != nil {
				return nil, err
			}
		} else if err := messageIndexRefusal(input.Body, s.deps.Origins); err != nil {
			return nil, err
		}
	}
	if issueKey != nil {
		held, err := issueHeld(ctx, q, *issueKey)
		if err != nil {
			return nil, err
		}
		if !held {
			return nil, errStepTargetUnreadable
		}
		if _, err := visiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: issueKey}, bodyPersonMentions(input.Body, s.deps.Origins), nil); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func laterPostAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.RecoveryUnreadable, "this server does not read the message: only the call says whether a server that reads it answers")
}

func (s *server) judgeMessageReply(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(messageReplyInput)
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		if _, unnamed := sessionActorOf(ctx, q, caller.actor, input.Actor); caller.human || unnamed != nil || !errors.Is(err, errStepTargetUnreadable) {
			return nil, err
		}
		refusal, err := missingMessageRefusal(ctx, q, step.path.PathValue("id"), err)
		if errors.Is(refusal, errLaterPost) {
			return laterPostAtCall(), nil
		}
		if err == nil {
			err = refusal
		}
		return nil, err
	}
	writer, err := issueWriterOf(ctx, q, caller, input.Actor)
	if err != nil {
		return nil, err
	}
	actor := writer.actor
	body := input.Body != nil || !step.memberSent("body")
	if err := deliveryReplyRefusal(actor, input.Attempt, body, input.Error != nil); err != nil {
		return nil, err
	}
	if input.Body != nil {
		if _, err := messageBody(*input.Body, apicode.MessageInput); err != nil {
			return nil, err
		}
	}
	if err := replyInputRefusal(input, body); err != nil {
		return nil, err
	}
	message, err := s.deliveredMessage(ctx, q, step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if err := withdrawnMessageRefusal(message.DeletedAt != nil); err != nil {
		return nil, err
	}
	var planned error
	if input.Body != nil {
		if input.InReplyToBlock != nil {
			_, _, err := s.planReplyBlock(ctx, q, actor, refs.ItemMessage, message.ID, *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence)
			if planned, err = deferredRefusal(err); err != nil {
				return nil, err
			}
		}
		if planned == nil {
			if err := messageIndexRefusal(*input.Body, s.deps.Origins); err != nil {
				return nil, err
			}
		}
	}
	attempt, err := deliveryAttemptOf(ctx, q, deliveryAttemptSelect, message.ID, input.Attempt)
	if err != nil {
		return nil, err
	}
	intentNamesActor, err := pendingIntentNamesSession(ctx, q, message, attempt, input.Attempt, actor.ID)
	if err != nil {
		return nil, err
	}
	if !attemptIsFor(attempt.SessionID, actor.ID) && !intentNamesActor {
		return ruleAtCallOf(apicode.ReplyForbidden,
			"the attempt names another session, and only the Envoy listener says whether this one holds the message's role or replaced that session"), nil
	}
	if err := replierRefusal(attempt, actor, roleHolderReply{}, messageTarget(message.Target), intentNamesActor); err != nil {
		return nil, err
	}
	if intentNamesActor {
		attempt.SessionID = actor.ID
	}
	if err := commandOutcomeRefusal(input.CommandOutcome != nil, message, attempt, actor); err != nil {
		return nil, err
	}
	query, _ := step.decoded.query.(messageRepliesV2Query)
	switch {
	case attempt.ReplyID != nil:
		if err := followUpBlockRefusal(query.FollowUp, input.InReplyToBlock, message.ID); err != nil {
			return nil, err
		}
		answer, err := s.loadMessage(ctx, q, messageIssueKey(message), *attempt.ReplyID)
		if err != nil {
			return nil, err
		}
		if err := commandOutcomeFollowUpRefusal(input.CommandOutcome != nil && query.FollowUp && body, answer, actor); err != nil {
			return nil, err
		}
		if body && query.FollowUp {
			return nil, withdrawnMessageRefusal(answer.DeletedAt != nil)
		}
	case input.Error != nil:
	default:
		return nil, planned
	}
	return nil, nil
}

func (s *server) judgeMessageEdit(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(editMessageInput)
	actor, err := correctionActorOf(ctx, q, caller.actor, caller.human, input.Actor, step.decoded.sessionSent())
	if err != nil {
		return nil, err
	}
	bodySent := step.memberSent("body")
	if bodySent {
		if input.Body, err = messageBody(input.Body, apicode.InvalidMessage); err != nil {
			return nil, err
		}
	}
	message, err := s.loadMessage(ctx, q, "", step.path.PathValue("id"))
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
	_, err = refs.PlanItemIndex(index.Edited(), refs.ItemMessage, message.ID, input.Body, s.deps.Origins, time.Time{}, nil, nil)
	return nil, err
}

func (s *server) judgeMessageDelete(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input, _ := step.decoded.body.(actorInput)
	actor, err := correctionActorOf(ctx, q, caller.actor, caller.human, input.Actor, step.decoded.sessionSent())
	if err != nil {
		return nil, err
	}
	message, err := s.loadMessage(ctx, q, "", step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, messageCorrectionRefusal(message, actor, "delete", "deleted")
}

func messageIndexRefusal(body string, origins text.Origins) error {
	_, err := refs.PlanItemIndex(refs.ItemIndex{}, refs.ItemMessage, "", body, origins, time.Time{}, nil, nil)
	return err
}
