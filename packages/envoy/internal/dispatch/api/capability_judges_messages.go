package api

// capability_judges_messages.go holds the judges of the message routes a capability check judges,
// each running its route's handler rules in the handler's order on the check's read-only
// transaction, with the predicates the handler calls. A body the check leaves out, as a client
// sends a check no prose, is one the call sends: no rule reads its words, and a rule that reads
// whether it is sent takes it as sent.

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/messages", (*server).judgeIssueMessage)
	_ = declareCapabilityJudge("POST /api/v2/agents/{session_id}/messages", (*server).judgeAgentMessage)
	_ = declareCapabilityJudge("POST /api/v2/messages/{id}/replies", (*server).judgeMessageReply)
	_ = declareTargetsReadByJudge("POST /api/v2/messages/{id}/replies")
	_ = declareCapabilityJudge("PATCH /api/v2/messages/{id}", (*server).judgeMessageEdit)
	_ = declareCapabilityJudge("DELETE /api/v2/messages/{id}", (*server).judgeMessageDelete)
)

// judgeIssueMessage judges a step of POST /api/v2/issues/{key}/messages as postIssueMessage
// answers it: a bearer's session (bearerSessionActor), then the message's create
// (judgeMessageCreate).
func (s *server) judgeIssueMessage(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(createMessageInput)
	actor := caller.actor
	if !caller.human {
		var err error
		if actor, err = sessionActorOf(caller.actor, input.Actor); err != nil {
			return nil, err
		}
	}
	key := step.path.PathValue("key")
	return s.judgeMessageCreate(ctx, q, actor, &key, input, step.memberSent("body"))
}

// judgeAgentMessage judges a step of POST /api/v2/agents/{session_id}/messages as
// createAgentMessageV2 answers it: the person the caller acts for (actingPerson, stepActingPerson),
// then the send's create (judgeMessageCreate). A delivery the check leaves out is one of the modes
// the tool's schema holds the call to, each of which validateMessageRouting takes alike.
func (s *server) judgeAgentMessage(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	actor, err := stepActingPerson(caller, step)
	if err != nil {
		return nil, err
	}
	input := step.decoded.body.(createAgentMessageInput)
	if !step.memberSent("delivery") {
		input.Delivery = "btw"
	}
	return s.judgeMessageCreate(ctx, q, actor, nil, input.messageTo(step.path.PathValue("session_id")), step.memberSent("body"))
}

// judgeMessageCreate judges the create createStoredMessage makes of input, by actor, on the issue
// issueKey or none, in its order, reading on q with no lock what the write reads under the issue's
// owner lock: the body where the check sends it (messageBody) and the routing
// (validateMessageRouting), the message a reply names (loadMessageReplyParent), its delete and its
// block, then the index the body is planned into, the issue the write locks and reads (lockIssue,
// which the handler's requireIssueV2 found; issueHeld here, as readStepTargets reads it), and last
// the send of a targeted message (messageSendAtCall). The message's node refuses nothing a step can
// meet.
func (s *server) judgeMessageCreate(ctx context.Context, q queryer, actor model.Actor, issueKey *string, input createMessageInput, bodySent bool) (*ruleAtCall, error) {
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
	}
	return messageSendAtCall(ctx, q, actor, input)
}

// messageSendAtCall is the send a targeted message's create makes once its transaction has
// committed (createStoredMessage): the send's settle reads the attempt again under the claim the
// send took (completeMessageDelivery, settleMessageDelivery), which only the call itself takes, so
// the step is at-call where the message is targeted, as the write decides it: a person's reply
// that names no target goes where its thread's root went (threadRootDelivery).
func messageSendAtCall(ctx context.Context, q queryer, actor model.Actor, input createMessageInput) (*ruleAtCall, error) {
	target := input.Target
	if target == nil && input.InReplyTo != nil && actor.Kind == "user" {
		root, _, err := threadRootDelivery(ctx, q, *input.InReplyTo)
		if err != nil {
			return nil, err
		}
		target = root
	}
	if target == nil {
		return nil, nil
	}
	return ruleAtCallOf(apicode.NotFound, "the send after the message's commit reads its attempt again under the claim it took, which only the call itself takes"), nil
}

// judgeMessageReply judges a step of POST /api/v2/messages/{id}/replies as replyMessageV2 answers
// it: a bearer caller, which the write checks before it reads the message, then the message
// (stepTargetsReadable), then answerMessageDelivery's rules in its order, reading on q with no lock
// what the write reads under the issue's and the attempt's. Whether a session the attempt does not
// name may answer it is the Envoy listener's to say (lookUpRoleHolderReply, keptMessageReplier),
// which no transaction may wrap, so such a reply is at-call.
func (s *server) judgeMessageReply(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if err := bearerCallerRefusal(!caller.human, apicode.ReplyForbidden, "reply requires an agent bearer token"); err != nil {
		return nil, err
	}
	if err := s.stepTargetsReadable(ctx, q, caller, step); err != nil {
		return nil, err
	}
	input := step.decoded.body.(messageReplyInput)
	writer, err := issueWriterOf(caller, input.Actor)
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
	// The write plans the reply's block and its index before its locks and answers the block's
	// refusal only where it posts the reply, below.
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
	if attempt.SessionID != actor.ID {
		return ruleAtCallOf(apicode.ReplyForbidden,
			"the attempt names another session, and only the Envoy listener says whether this one holds the message's role or replaced that session"), nil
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

// judgeMessageEdit judges a step of PATCH /api/v2/messages/{id} as editMessageV2 answers it: the
// caller correctionActor resolves, the body where the check sends it, the correction's refusals on
// the message (messageCorrectionRefusal), then the index the new body is planned into.
func (s *server) judgeMessageEdit(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(editMessageInput)
	actor, err := correctionActorOf(caller.actor, caller.human, input.Actor, step.decoded.sessionSent())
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

// judgeMessageDelete judges a step of DELETE /api/v2/messages/{id} as deleteMessageV2 answers it:
// the caller correctionActor resolves, then the correction's refusals on the message
// (messageCorrectionRefusal).
func (s *server) judgeMessageDelete(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input, _ := step.decoded.body.(actorInput)
	actor, err := correctionActorOf(caller.actor, caller.human, input.Actor, step.decoded.sessionSent())
	if err != nil {
		return nil, err
	}
	message, err := s.loadMessage(ctx, q, "", step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, messageCorrectionRefusal(message, actor, "delete", "deleted")
}

// messageIndexRefusal is the refusal of the index a message's new body is planned into, where its
// message is one no index holds yet (planPendingItem): the index plans the body alone
// (refs.PlanItemIndex).
func messageIndexRefusal(body string, origins text.Origins) error {
	_, err := refs.PlanItemIndex(refs.ItemIndex{}, refs.ItemMessage, "", body, origins, time.Time{}, nil, nil)
	return err
}
