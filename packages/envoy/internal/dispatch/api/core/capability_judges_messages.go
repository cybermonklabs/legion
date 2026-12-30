package core

import (
	"context"

	"time"

	apiMoveContext "context"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/messages", (*Server).judgeIssueMessage)
)

func (s *Server) judgeIssueMessage(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(CreateMessageInput)
	actor := caller.Actor
	if !caller.Human {
		var err error
		if actor, err = SessionActorOf(ctx, q, caller.Actor, input.Actor); err != nil {
			return nil, err
		}
	}
	key := step.Path.PathValue("key")
	return s.JudgeMessageCreate(ctx, q, caller, actor, &key, input, step.MemberSent("body"))
}

func (s *Server) JudgeMessageCreate(ctx context.Context, q Queryer, caller RuleCaller, actor model.Actor, issueKey *string, input CreateMessageInput, bodySent bool) (*RuleAtCall, error) {
	if bodySent {
		body, err := MessageBody(input.Body, apicode.InvalidMessage)
		if err != nil {
			return nil, err
		}
		input.Body = body
	}
	if _, err := validateMessageRouting(&input); err != nil {
		return nil, err
	}
	parent, err := LoadMessageReplyParent(ctx, q, issueKey, input.Target, input.InReplyTo)
	if err != nil {
		return nil, err
	}
	if parent.ID != "" {
		if err := originalReferenceReadable(ctx, q, caller, ProjectPathMessageForAPI, StepPath{"id": parent.ID}); err != nil {
			return nil, err
		}
	}
	if err := WithdrawnMessageRefusal(parent.Deleted); err != nil {
		return nil, err
	}
	if input.InReplyToBlock != nil {
		if _, _, err := s.PlanReplyBlock(ctx, q, actor, refs.ItemMessage, parent.ID, *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence); err != nil {
			return nil, err
		}
	}
	if bodySent {
		if issueKey == nil && input.InReplyTo == nil {
			if _, err := refs.PlanNewItemIndex(refs.ItemMessage, input.Body, s.Deps.Origins, nil); err != nil {
				return nil, err
			}
		} else if err := MessageIndexRefusal(input.Body, s.Deps.Origins); err != nil {
			return nil, err
		}
	}
	if issueKey != nil {
		held, err := IssueHeld(ctx, q, *issueKey)
		if err != nil {
			return nil, err
		}
		if !held {
			return nil, ErrStepTargetUnreadable
		}
		if _, err := VisiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: issueKey}, bodyPersonMentions(input.Body, s.Deps.Origins), nil); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func MessageIndexRefusal(body string, origins text.Origins) error {
	_, err := refs.PlanItemIndex(refs.ItemIndex{}, refs.ItemMessage, "", body, origins, time.Time{}, nil, nil)
	return err
}

var (
	_ = DeclareCapabilityJudge("POST /api/v2/agents/{session_id}/messages", func(apiMoveServer *Server, arg0 apiMoveContext.Context, arg1 Queryer, arg2 RuleCaller, arg3 RuleStep) (*RuleAtCall, error) {
		return (&(*apiMoveServer)).judgeAgentMessage(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeAgentMessage(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	actor, err := StepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(CreateAgentMessageInput)
	return s.JudgeMessageCreate(ctx, q, caller, actor, nil, input.MessageTo(step.Path.PathValue("session_id")), step.MemberSent("body"))
}
