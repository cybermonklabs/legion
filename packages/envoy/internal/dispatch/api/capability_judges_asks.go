package api

import (
	"context"
	apiMoveContext "context"

	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asks"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var (
	_ = core.DeclareCapabilityJudge("PUT /api/v2/asks/{id}/followers/{session_id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeAskFollower(arg0, arg1, arg2, arg3)
	})
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/asks/{id}/followers/{session_id}", func(apiMoveServer *core.Server, arg0 apiMoveContext.Context, arg1 core.Queryer, arg2 core.RuleCaller, arg3 core.RuleStep) (*core.RuleAtCall, error) {
		return (&server{Server: apiMoveServer}).judgeAskFollower(arg0, arg1, arg2, arg3)
	})
)

func (s *server) judgeAskFollower(ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	askID := step.Path.PathValue("id")
	sessionID, refusal := core.FollowerSessionOf(step.Path.PathValue("session_id"), step.Route.Method != http.MethodDelete)
	if refusal != nil {
		return nil, refusal
	}
	if !caller.Human {
		input, _ := step.Decoded.Body.(core.ActorInput)
		named := input.Actor
		asTheSession, sessionErr := core.SessionActorOf(ctx, q, caller.Actor, named)
		if core.AskFollowerActsAsPerson(asTheSession, sessionErr, caller.Credential.Holds(model.ScopePerson), sessionID) {
			acting, err := core.StepActingPerson(ctx, q, caller, step)
			if err != nil {
				return nil, err
			}
			if err := core.PathSessionPersonRefusal(ctx, q, acting, sessionID); err != nil {
				return nil, err
			}
			if _, err := core.ActSessionOf(ctx, q, acting, named); err != nil {
				return nil, err
			}
		} else if sessionErr != nil {
			return nil, sessionErr
		}
	}
	if _, _, err := s.loadAskOwnerAndScope(ctx, q, askID); err != nil {
		return nil, missingTargetUnreadable(err)
	}
	if step.Route.Method != http.MethodDelete {
		return nil, nil
	}
	followers, err := asks.Followers(ctx, q, askID)
	if err != nil {
		return nil, err
	}
	return nil, unfollowRefusal(slices.ContainsFunc(followers, func(follower model.AskFollower) bool { return follower.SessionID == sessionID }))
}
