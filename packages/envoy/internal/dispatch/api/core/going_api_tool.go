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
		return none, GoingAgentRefusal(apicode.AgentCallRefused, "%s", err.Error())
	case operation.Writes():
		return none, GoingAgentRefusal(apicode.AgentWriteNotApproved,
			"a change waits for the person: propose %s as a row of a plan", operation.Name)
	}
	before, err := a.S.ViewerOf(ctx, caller.Actor)
	if err != nil {
		return none, a.S.GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	path := call.Target(operation)
	answer := a.serveRead(ctx, caller, path)
	if refusal := a.keepWorkerRead(ctx, request, caller.Actor, before, path, answer); refusal != nil {
		return none, refusal
	}
	return answer, nil
}
