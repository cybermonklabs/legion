package conversations

import (
	"context"
	apicontext "context"
	"errors"

	apiMoveContext "context"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/threads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"time"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/messages", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeIssueMessage(ctx, q, caller, step)
	})
)

func (s *Server) judgeIssueMessage(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(core.CreateMessageInput)
	actor := caller.Actor
	if !caller.Human {
		var err error
		if actor, err = core.SessionActorOf(ctx, q, caller.Actor, input.Actor); err != nil {
			return nil, err
		}
	}
	key := step.Path.PathValue("key")
	return s.JudgeMessageCreate(ctx, q, caller, actor, &key, input, step.MemberSent("body"))
}

func (s *Server) JudgeMessageCreate(ctx context.Context, q core.Queryer, caller core.RuleCaller, actor model.Actor, issueKey *string, input core.CreateMessageInput, bodySent bool) (*core.RuleAtCall, error) {
	if bodySent {
		body, err := conversationkit.MessageBody(input.Body, apicode.InvalidMessage)
		if err != nil {
			return nil, err
		}
		input.Body = body
	}
	if _, err := conversationkit.ValidateMessageRouting(&input); err != nil {
		return nil, err
	}
	parent, err := conversationkit.LoadMessageReplyParent(ctx, q, issueKey, input.Target, input.InReplyTo)
	if err != nil {
		return nil, err
	}
	if parent.ID != "" {
		err := issuekit.OriginalReferenceReadable(ctx, q, caller, core.ProjectPathMessageForAPI, core.StepPath{"id": parent.ID})
		if issueKey == nil && errors.Is(err, core.ErrStepTargetUnreadable) {
			err = conversationkit.ErrReplyParentOutsideConversation
		}
		if err != nil {
			return nil, err
		}
	}
	if err := conversationkit.WithdrawnMessageRefusal(parent.Deleted); err != nil {
		return nil, err
	}
	if input.InReplyToBlock != nil {
		if _, _, err := conversationkit.Of(s.Server).PlanReplyBlock(ctx, q, actor, conversationkit.AnsweredMessage(parent.ID), *input.InReplyToBlock, "in_reply_to_block", apicode.InvalidMessage, input.Quote, input.Occurrence); err != nil {
			return nil, err
		}
	}
	if bodySent {
		if issueKey == nil && input.InReplyTo == nil {
			if _, err := refs.PlanNewItemIndex(refs.ItemMessage, input.Body, s.Deps.Origins, nil); err != nil {
				return nil, err
			}
		} else if err := conversationkit.MessageIndexRefusal(input.Body, s.Deps.Origins); err != nil {
			return nil, err
		}
	}
	if issueKey != nil {
		held, err := core.IssueHeld(ctx, q, *issueKey)
		if err != nil {
			return nil, err
		}
		if !held {
			return nil, core.ErrStepTargetUnreadable
		}
		if _, err := core.VisiblePersonMentions(ctx, q, threads.Write{IssueKey: issueKey}, threads.PeopleIn(input.Body, s.Deps.Origins), nil); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/agents/{session_id}/messages", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeAgentMessage(arg0, arg1, arg2, arg3)
	})

	_ = core.DeclareCapabilityJudge("PATCH /api/v2/messages/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeMessageEdit(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/messages/{id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&Server{Server: apiMoveServer}).judgeMessageDelete(arg0, arg1, arg2, arg3)
	})
)

func (s *Server) judgeAgentMessage(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	actor, err := requestkit.StepActingPerson(ctx, q, caller, step)
	if err != nil {
		return nil, err
	}
	input := step.Decoded.Body.(CreateAgentMessageInput)
	return Of(s.Server).JudgeMessageCreate(ctx, q, caller, actor, nil, input.MessageTo(step.Path.PathValue("session_id")), step.MemberSent("body"))
}

func (s *Server) judgeMessageEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(EditMessageInput)
	actor, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, step.Decoded.SessionSent())
	if err != nil {
		return nil, err
	}
	bodySent := step.MemberSent("body")
	if bodySent {
		if input.Body, err = conversationkit.MessageBody(input.Body, apicode.InvalidMessage); err != nil {
			return nil, err
		}
	}
	message, err := conversationkit.Of(s.Server).LoadMessage(ctx, q, "", step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	if err := MessageCorrectionRefusal(message, actor, "edit", "edited"); err != nil || !bodySent {
		return nil, err
	}
	index, err := refs.ReadItemIndex(ctx, q, refs.ItemMessage, message.ID)
	if err != nil {
		return nil, err
	}
	_, err = refs.PlanItemIndex(index.Edited(), refs.ItemMessage, message.ID, input.Body, s.Deps.Origins, time.Time{}, nil, nil)
	return nil, err
}

func (s *Server) judgeMessageDelete(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input, _ := step.Decoded.Body.(core.ActorInput)
	actor, err := requestkit.CorrectionActorOf(ctx, q, caller.Actor, caller.Human, input.Actor, step.Decoded.SessionSent())
	if err != nil {
		return nil, err
	}
	message, err := conversationkit.Of(s.Server).LoadMessage(ctx, q, "", step.Path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	return nil, MessageCorrectionRefusal(message, actor, "delete", "deleted")
}
