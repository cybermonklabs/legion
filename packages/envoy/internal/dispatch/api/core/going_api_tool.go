package core

import (
	"context"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func (a *AgentListener) dispatchToolCall(
	ctx context.Context,
	request agentwire.CallRequest,
	caller ResolvedCaller,
) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	var none agentwire.CallAnswer
	call, err := goingapi.ParseCall(request.Arguments)
	if err != nil {
		return none, GoingAgentRefusal(apicode.AgentBadRequest, "%s", err.Error())
	}
	operation, _, err := a.S.GoingAPI.Resolve(call)
	switch {
	case err != nil:
		return none, GoingAgentRefusal(apicode.AgentBadRequest, "%s", err.Error())
	case operation.Writes():
		return none, GoingAgentRefusal(apicode.AgentWriteNotApproved,
			"a change waits for the person: propose %s as a row of a plan", operation.Name)
	}
	return a.plannerRead(ctx, request, caller, call.Target(operation))
}
