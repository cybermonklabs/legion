package api

import (
	"context"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

type listenerWire struct{ a *AgentListener }

func wireError(refusal *agentwire.Error) error {
	if refusal == nil {
		return nil
	}
	return refusal
}

func (l listenerWire) Hello(ctx context.Context, request agentwire.HelloRequest) (agentwire.HelloAnswer, error) {
	answer, refusal := l.a.hello(ctx, request)
	return answer, wireError(refusal)
}

func (l listenerWire) Claim(ctx context.Context, request agentwire.ClaimRequest) (agentwire.ClaimAnswer, error) {
	answer, refusal := l.a.claim(ctx, request)
	return answer, wireError(refusal)
}

func (l listenerWire) Renew(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
	answer, refusal := l.a.renew(ctx, request)
	return answer, wireError(refusal)
}

func (l listenerWire) Step(ctx context.Context, request agentwire.StepRequest) (agentwire.StepAnswer, error) {
	answer, refusal := l.a.step(ctx, request)
	return answer, wireError(refusal)
}

func (l listenerWire) Frames(ctx context.Context, request agentwire.FramesRequest) (agentwire.FramesAnswer, error) {
	answer, refusal := l.a.frames(ctx, request)
	return answer, wireError(refusal)
}

func (l listenerWire) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	answer, refusal := l.a.call(ctx, request)
	return answer, wireError(refusal)
}

func (l listenerWire) End(ctx context.Context, request agentwire.EndRequest) error {
	_, refusal := l.a.end(ctx, request)
	return wireError(refusal)
}

func (s *server) agentOf(ctx context.Context) (*goingagent.Agent, *AgentListener) {
	ctx, cancel := context.WithCancel(ctx)
	listener := &AgentListener{s: s, ctx: ctx, cancel: cancel, closed: make(chan struct{}),
		slots: make(chan struct{}, goingCallSlots), plans: true, decisionTime: goingPlannerDecisionTime}
	listener.leaseSlots.Store(goingagent.RunSlots)
	agent := &goingagent.Agent{Wire: listenerWire{a: listener}, Log: s.log(), Instance: "planner"}
	agent.Writer = s.deps.ChangeWriter
	if proser, streams := s.deps.Answerer.(goingagent.Proser); streams {
		agent.Proser = proser
	}
	return agent, listener
}

func (a *AgentListener) stopInTest() {
	a.cancel()
	a.wg.Wait()
}
