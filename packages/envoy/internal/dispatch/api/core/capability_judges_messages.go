package core

import "context"

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/messages", (*Server).judgeIssueMessage)
)

func (s *Server) judgeIssueMessage(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(CreateMessageInput)
	key := step.Path.PathValue("key")
	return JudgeOnMessageRoute(ctx, func(ctx context.Context) (*RuleAtCall, error) {
		comment, err := s.IssueMessageComment(ctx, q, key, input, func() bool {
			writer, err := IssueWriterOf(ctx, q, caller, input.Actor)
			return err == nil && writer.Actor.Kind == "user"
		})
		if err != nil {
			return nil, err
		}
		return s.JudgeCommentWrite(ctx, q, caller, IssueOwner(key), comment, step.MemberSent("body"), nil)
	})
}
