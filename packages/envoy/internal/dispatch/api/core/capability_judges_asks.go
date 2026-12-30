package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/inbox"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/asks", (*Server).judgeAskCreate)
	_ = DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/asks", (*Server).judgeAskCreate)
)

func (s *Server) judgeAskCreate(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	input := step.Decoded.Body.(CreateAskInput)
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
	if _, err := normalizeAskKind(input.Kind); err != nil {
		return nil, err
	}
	if sent := step.MemberSent("question"); sent {
		if err := ValidateAskInputLength(input.Question, "question"); err != nil {
			return nil, err
		}
	}
	question, options := pmdoc.LineFeeds(input.Question), AskLineFed(input.Options)
	sent := step.MemberSent("question")
	if sent {
		if err := ValidateAskQuestion(question); err != nil {
			return nil, err
		}
	}
	if err := ValidateAskOptions(options); err != nil {
		return nil, err
	}
	if sent {
		if err := ValidateAskWording(question, options); err != nil {
			return nil, err
		}
	}
	if _, err := NormalizeAskUrgency(input.Urgency); err != nil {
		return nil, err
	}
	if input.AskedOf != nil {
		if _, err := AllowedProjectLogin(ctx, q, *input.AskedOf, askOwnerProject(ctx, q, step.Path, own)); err != nil {
			return nil, err
		}
	}
	if err := OpenOwnerRefusal(ctx, q, own, RefusedWhenClosed); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, own, input.Anchor, false)
	}
	_, err := VisiblePersonMentions(ctx, q, inbox.MentionWrite{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID},
		bodyPersonMentions(question, s.Deps.Origins), nil)
	return nil, err
}
