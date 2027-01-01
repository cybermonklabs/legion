package api

import (
	"context"

	"errors"

	"net/http"

	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var (
	_ = core.DeclareCapabilityJudge("PUT /api/v2/comments/{id}/followers/{session_id}", judgeThreadFollower)
	_ = core.DeclareCapabilityJudge("DELETE /api/v2/comments/{id}/followers/{session_id}", judgeThreadFollower)
)

func judgeThreadFollower(_ *core.Server, ctx context.Context, q core.Queryer, caller core.RuleCaller, step core.RuleStep) (*core.RuleAtCall, error) {
	follows := step.Route.Method != http.MethodDelete
	sessionID, refusal := apiasks.JudgeFollowerSession(ctx, q, caller, step, follows)
	err := conversations.DirectPostWriteRefusal(ctx, q, step.Path.PathValue("id"))
	if refusal != nil && (err == nil || errors.Is(err, core.ErrStepTargetUnreadable)) {
		err = refusal
	}
	if err != nil {
		return nil, err
	}
	_, err = conversations.FollowableThread(ctx, q, core.ApiV2, step.Path.PathValue("id"), sessionID, follows)
	return nil, err
}
