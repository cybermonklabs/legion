package conversations

import (
	"context"
	apicontext "context"

	apiMoveContext "context"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

var (
	_ = core.DeclareCapabilityJudge("POST /api/v2/issues/{key}/messages", func(s *core.Server, ctx apicontext.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
		return Of(s).judgeIssueMessage(ctx, q, caller, step)
	})
)

func (s *Server) judgeIssueMessage(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(core.CreateMessageInput)
	key := step.Path.PathValue("key")
	return conversationkit.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		comment, err := conversationkit.Of(s.Server).IssueMessageComment(ctx, q, key, input, func() bool {
			writer, err := conversationkit.IssueWriterOf(ctx, q, caller, input.Actor)
			return err == nil && writer.Actor.Kind == "user"
		})
		if err != nil {
			return nil, err
		}
		return conversationkit.Of(s.Server).JudgeCommentWrite(ctx, q, caller, core.IssueOwner(key), comment, step.MemberSent("body"), nil)
	})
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
	return conversationkit.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		if err := (&Server{Server: s.Server}).AgentMessageRefusal(ctx, q, step.Path.PathValue("session_id"), input); err != nil {
			return nil, err
		}
		session, err := core.RequestSessionID(step.Path)
		if err != nil {
			return nil, err
		}
		return conversationkit.Of(s.Server).JudgeCommentWrite(ctx, q, caller, core.SessionOwner(session), input.DirectPost().Comment(), step.MemberSent("body"),
			&conversationkit.DirectPost{Actor: actor, Session: session})
	})
}

func (s *Server) judgeMessageEdit(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	input := step.Decoded.Body.(EditMessageInput)
	return conversationkit.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		return s.JudgeCommentEditOf(ctx, q, caller, step, EditCommentInput{Body: input.Body, Actor: input.Actor})
	})
}

func (s *Server) judgeMessageDelete(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	return conversationkit.JudgeOnMessageRoute(ctx, func(ctx context.Context) (*core.RuleAtCall, error) {
		return s.JudgeCommentDelete(ctx, q, caller, step)
	})
}
