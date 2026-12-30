package api

import (
	"context"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

func (a *AgentListener) dispatchToolCall(
	ctx context.Context,
	request agentwire.CallRequest,
	caller resolvedCaller,
) (agentwire.CallAnswer, *agentwire.Error) {
	var none agentwire.CallAnswer
	call, err := goingapi.ParseCall(request.Arguments)
	if err != nil {
		return none, goingAgentRefusal(agentwire.CodeBadRequest, "%s", err.Error())
	}
	operation, _, err := a.s.goingAPI.Resolve(call)
	switch {
	case err != nil:
		return none, goingAgentRefusal(agentwire.CodeCallRefused, "%s", err.Error())
	case operation.Writes():
		return none, goingAgentRefusal(agentwire.CodeWriteNotApproved,
			"a change waits for the person: propose %s as a row of a plan", operation.Name)
	}
	return a.serveRead(ctx, caller, call.Target(operation)), nil
}
