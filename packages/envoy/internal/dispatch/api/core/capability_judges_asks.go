package core

import (
	"context"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/asks", (*Server).judgeAskCreate)
	_ = DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/asks", (*Server).judgeAskCreate)
)

func (s *Server) judgeAskCreate(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(askroutes.CreateAskInput)
	own := IssueOwner(step.Path.PathValue("key"))
	if step.Path.PathValue("key") == "" {
		_, document, err := s.DocumentOwnerOf(ctx, q, step.Path.PathValue("id"), ApiV2, RefusesDeleted)
		if err != nil {
			return nil, err
		}
		own = document
	}
	if _, err := IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	if err := askroutes.RefuseNewAsk(input, step.MemberSent("question")); err != nil {
		return nil, err
	}
	if input.AskedOf != nil {
		if _, err := AllowedProjectLogin(ctx, q, *input.AskedOf, func() (string, error) {
			if access.HidesTarget(ctx, step.Path.PathValue("id"), step.Path.PathValue("key")) {
				return "", nil
			}
			return s.AskReads().In(q).OwnerProject(ctx, own.IssueKey, own.ArtifactID)
		}); err != nil {
			return nil, err
		}
	}
	if err := OpenOwnerRefusal(ctx, q, own, RefusedWhenClosed); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, own, input.Anchor, docs.MarkAsk)
	}
	_, err := VisiblePersonMentions(ctx, q, threads.Write{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID},
		threads.PeopleIn(lineending.ToLF(input.Question), s.Deps.Origins), nil)
	return nil, err
}
