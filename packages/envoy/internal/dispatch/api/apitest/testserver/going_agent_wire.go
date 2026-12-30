//go:build testhooks

package testserver

import (
	"context"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

type listenerWire struct{ a *core.AgentListener }

func (l listenerWire) Hello(ctx context.Context, request agentwire.HelloRequest) (agentwire.HelloAnswer, error) {
	answer, refusal := core.AgentListenerHelloForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Claim(ctx context.Context, request agentwire.ClaimRequest) (agentwire.ClaimAnswer, error) {
	answer, refusal := core.AgentListenerClaimForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Renew(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
	answer, refusal := core.AgentListenerRenewForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Step(ctx context.Context, request agentwire.StepRequest) (agentwire.StepAnswer, error) {
	answer, refusal := core.AgentListenerStepForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Frames(ctx context.Context, request agentwire.FramesRequest) (agentwire.FramesAnswer, error) {
	answer, refusal := core.AgentListenerFramesForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	answer, refusal := core.AgentListenerCallForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) End(ctx context.Context, request agentwire.EndRequest) error {
	_, refusal := core.AgentListenerEndForTest(l.a, ctx, request)
	return apitest.WireError(refusal)
}

func AgentOf(s *api.ServerForTest, ctx context.Context) (*goingagent.Agent, *core.AgentListener) {
	ctx, cancel := context.WithCancel(ctx)
	listener := api.NewAgentListenerForTest(api.AgentListenerFieldsForTest{S: s, Ctx: ctx, Cancel: cancel, Closed: make(chan struct{}),
		Slots: make(chan struct{}, core.GoingCallSlots), Plans: true, DecisionTime: api.GoingPlannerDecisionTimeForTest})
	core.AgentListenerLeaseSlotsForTest(listener).Store(goingagent.RunSlots)
	agent := &goingagent.Agent{Wire: listenerWire{a: listener}, Log: api.ServerLogForTest(s), Instance: "planner"}
	agent.Writer = api.ServerDepsForTest(s).ChangeWriter
	if proser, streams := api.ServerDepsForTest(s).Answerer.(goingagent.Proser); streams {
		agent.Proser = proser
	}
	return agent, listener
}

func stopInTest(a *core.AgentListener) {
	a.Cancel()
	core.AgentListenerWgForTest(a).Wait()
}
