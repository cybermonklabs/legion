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
	return nil, s.judgeMessageCreate(ctx, q, actor, &key, input, messageMemberSent(step, "body"))
}

// judgeAgentMessage judges a step of POST /api/v2/agents/{session_id}/messages as
// createAgentMessageV2 answers it: the person the caller acts for (actingPerson), then the send's
// create (judgeMessageCreate). A delivery the check leaves out is one of the modes the tool's
// schema holds the call to, each of which validateMessageRouting takes alike.
func (s *server) judgeAgentMessage(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if err := personScopeRefusal(caller.credential); err != nil {
		return nil, err
	}
	actor, err := actingPersonOf(caller.actor, messageSessionSent(step))
	if err != nil {
		return nil, err
	}
	input := step.decoded.body.(createAgentMessageInput)
	if !messageMemberSent(step, "delivery") {
		input.Delivery = "btw"
	}
	return nil, s.judgeMessageCreate(ctx, q, actor, nil, input.messageTo(step.path.PathValue("session_id")), messageMemberSent(step, "body"))
}

// judgeMessageCreate judges the create createStoredMessage makes of input, by actor, on the issue
// issueKey or none, in its order, reading on q with no lock what the write reads under the issue's
// owner lock: the body where the check sends it (messageBody) and the routing
// (validateMessageRouting), the message a reply names (loadMessageReplyParent), its delete and its
// block, then the index the body is planned into. The message's node and the send that follows
// the write's commit refuse nothing a step can meet.
func (s *server) judgeMessageCreate(ctx context.Context, q queryer, actor model.Actor, issueKey *string, input createMessageInput, bodySent bool) error {
	if bodySent {
		body, err := messageBody(input.Body, apicode.InvalidMessage)
		if err != nil {
			return err
		}
		input.Body = body
	}
	if _, err := validateMessageRouting(&input); err != nil {
		return err
	}
	parent, err := loadMessageReplyParent(ctx, q, issueKey, input.Target, input.InReplyTo)
	if err != nil {
		return err
	}
	if err := withdrawnMessageRefusal(parent.Deleted); err != nil {
		return err
	}
	if input.InReplyToBlock != nil {
		if _, _, err := s.planReplyBlock(ctx, q, actor, refs.ItemMessage, parent.ID, *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence); err != nil {
			return err
		}
	}
	if !bodySent {
		return nil
	}
	if issueKey == nil && input.InReplyTo == nil {
		_, err = refs.PlanNewItemIndex(refs.ItemMessage, input.Body, s.deps.Origins, nil)
		return err
	}
	return messageIndexRefusal(input.Body, s.deps.Origins)
}

// judgeMessageReply judges a step of POST /api/v2/messages/{id}/replies as replyMessageV2 answers
// it: a bearer caller, then answerMessageDelivery's rules in its order, reading on q with no lock
// what the write reads under the issue's and the attempt's. Whether a session the attempt does not
// name may answer it is the Envoy listener's to say (lookUpRoleHolderReply, keptMessageReplier),
// which no transaction may wrap, so such a reply is at-call.
func (s *server) judgeMessageReply(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	if err := bearerCallerRefusal(!caller.human, apicode.ReplyForbidden, "reply requires an agent bearer token"); err != nil {
		return nil, err
	}
	input := step.decoded.body.(messageReplyInput)
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	actor := writer.actor
	body := input.Body != nil || !messageMemberSent(step, "body")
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
			"the attempt names another session, and only the Envoy listener says whether this one holds the message's role or replaced that session", replierRefusal), nil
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
	actor, err := messageCorrectionActorOf(caller, input.Actor, messageSessionSent(step))
	if err != nil {
		return nil, err
	}
	bodySent := messageMemberSent(step, "body")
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
	actor, err := messageCorrectionActorOf(caller, input.Actor, messageSessionSent(step))
	if err != nil {
		return nil, err
	}
	message, err := s.loadMessage(ctx, q, "", step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, messageCorrectionRefusal(message, actor, "delete", "deleted")
}

// messageCorrectionActorOf is the writer correctionActor resolves for caller, supplied, the actor
// the body names, and sent, the session parameter as the step sends it: the person a credential
// holding the person scope acts for where neither it nor the body names a session (actingPerson),
// and otherwise the caller requireActor resolves, which is requestWriter's (issueWriterOf).
func messageCorrectionActorOf(caller ruleCaller, supplied *model.Actor, sent string) (model.Actor, error) {
	if !credentialProvesSession(caller.actor) && !actorNamesWriter(supplied) && caller.credential.Holds(model.ScopePerson) {
		if err := personScopeRefusal(caller.credential); err != nil {
			return model.Actor{}, err
		}
		return actingPersonOf(caller.actor, sent)
	}
	writer, err := issueWriterOf(caller, supplied)
	return writer.actor, err
}

// messageIndexRefusal is the refusal of the index a message's new body is planned into, where its
// message is one no index holds yet (planPendingItem): the index plans the body alone
// (refs.PlanItemIndex).
func messageIndexRefusal(body string, origins text.Origins) error {
	_, err := refs.PlanItemIndex(refs.ItemIndex{}, refs.ItemMessage, "", body, origins, time.Time{}, nil, nil)
	return err
}

// messageMemberSent is whether the step's body names member.
func messageMemberSent(step ruleStep, member string) bool {
	_, sent := step.decoded.members[member]
	return sent
}

// messageSessionSent is the session parameter as the step sends it, as requestSessionSent reads
// a request's.
func messageSessionSent(step ruleStep) string {
	if values := step.decoded.values["session"]; len(values) > 0 {
		return values[0]
	}
	return ""
}
