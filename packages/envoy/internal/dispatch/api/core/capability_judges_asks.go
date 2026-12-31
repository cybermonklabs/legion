package core

import (
	"context"
	"time"

	"github.com/google/uuid"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

var (
	_ = DeclareCapabilityJudge("POST /api/v2/issues/{key}/asks", (*Server).judgeAskCreate)
	_ = DeclareCapabilityJudge("POST /api/v2/artifacts/{id}/asks", (*Server).judgeAskCreate)
)

func (s *Server) judgeAskCreate(ctx context.Context, q Queryer, caller RuleCaller, step RuleStep) (*RuleAtCall, error) {
	return s.JudgeNewAsk(ctx, q, caller, step.Path, step.Decoded.Body.(askroutes.CreateAskInput).AskInput, step.MemberSent("question"))
}

// JudgeNewAsk refuses a new ask on the issue or the document that path names, as its create would. It
// writes nothing. A rule that only the create itself can decide is the answer, and refuses nothing.
// questionSent is false for a check of a request that is still to say its question.
func (s *Server) JudgeNewAsk(
	ctx context.Context, q Queryer, caller RuleCaller, path PathValues, input askroutes.AskInput, questionSent bool,
) (*RuleAtCall, error) {
	own := IssueOwner(path.PathValue("key"))
	if path.PathValue("key") == "" {
		_, document, err := s.DocumentOwnerOf(ctx, q, path.PathValue("id"), ApiV2, RefusesDeleted)
		if err != nil {
			return nil, err
		}
		own = document
	}
	if _, err := IssueWriterOf(ctx, q, caller, input.Actor); err != nil {
		return nil, err
	}
	ask, err := askroutes.NewAskOf(input, questionSent)
	if err != nil {
		return nil, err
	}
	if input.AskedOf != nil {
		if _, err := AllowedProjectLogin(ctx, q, *input.AskedOf, func() (string, error) {
			return s.AskReads().In(q).OwnerProject(ctx, own.IssueKey, own.ArtifactID)
		}); err != nil {
			return nil, err
		}
	}
	under, err := askroutes.UnderOf(asking.Owner{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID}, input)
	if err != nil {
		return nil, err
	}
	if err := OpenOwnerRefusal(ctx, q, own, RefusedWhenClosed); err != nil {
		return nil, err
	}
	if under != nil {
		under.Reader = caller.Reader(ctx)
		if _, err := placeAskUnder(ctx, q, *own.IssueKey, *under, uuid.NewString(), time.Now()); err != nil {
			return nil, err
		}
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, own, input.Anchor, false)
	}
	_, err = VisiblePersonMentions(ctx, q, threads.Write{IssueKey: own.IssueKey, ArtifactID: own.ArtifactID},
		threads.PeopleIn(ask.Question, s.Deps.Origins), nil)
	return nil, err
}
