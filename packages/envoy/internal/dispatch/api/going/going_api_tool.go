package going

import (
	"context"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func (a *AgentListener) dispatchToolCall(
	ctx context.Context,
	request agentwire.CallRequest,
	caller core.ResolvedCaller,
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
		Of(a.S).logGoingWriteRefused(request, "the call writes and names no approved row")
		return none, GoingAgentRefusal(apicode.AgentWriteNotApproved,
			"a change waits for the person: propose %s as a row of a plan", operation.Name)
	}
	answer, refusal := a.plannerRead(ctx, request, caller, call.Target(operation))
	if ended := goingScopeEnded(answer); ended != nil {
		return none, ended
	}
	return answer, refusal
}

func (a *AgentListener) unleasedRead(ctx context.Context, request agentwire.CallRequest, caller core.ResolvedCaller, path string) (agentwire.CallAnswer, *apirefusal.AgentRefusal) {
	before, err := a.S.ViewerOf(ctx, caller.Actor)
	if err != nil {
		return agentwire.CallAnswer{}, Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	answer := a.serveRead(withGoingReadViewer(ctx, before), caller, path)
	if refusal := a.keepWorkerRead(ctx, request, caller.Actor, before, path, answer); refusal != nil {
		return agentwire.CallAnswer{}, refusal
	}
	return answer, nil
}
