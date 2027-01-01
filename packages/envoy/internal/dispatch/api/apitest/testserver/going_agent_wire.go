//go:build testhooks

package testserver

import (
	"context"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

type listenerWire struct{ a *apiMoveGoing.AgentListener }

func (l listenerWire) Hello(ctx context.Context, request agentwire.HelloRequest) (agentwire.HelloAnswer, error) {
	answer, refusal := apiMoveGoing.AgentListenerHelloForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Claim(ctx context.Context, request agentwire.ClaimRequest) (agentwire.ClaimAnswer, error) {
	answer, refusal := apiMoveGoing.AgentListenerClaimForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Renew(ctx context.Context, request agentwire.RenewRequest) (agentwire.RenewAnswer, error) {
	answer, refusal := apiMoveGoing.AgentListenerRenewForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Step(ctx context.Context, request agentwire.StepRequest) (agentwire.StepAnswer, error) {
	answer, refusal := apiMoveGoing.AgentListenerStepForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Frames(ctx context.Context, request agentwire.FramesRequest) (agentwire.FramesAnswer, error) {
	answer, refusal := apiMoveGoing.AgentListenerFramesForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	answer, refusal := apiMoveGoing.AgentListenerCallForTest(l.a, ctx, request)
	return answer, apitest.WireError(refusal)
}

func (l listenerWire) End(ctx context.Context, request agentwire.EndRequest) error {
	_, refusal := apiMoveGoing.AgentListenerEndForTest(l.a, ctx, request)
	return apitest.WireError(refusal)
}

func AgentOf(s *api.ServerForTest, ctx context.Context) (*goingagent.Agent, *apiMoveGoing.AgentListener) {
	ctx, cancel := context.WithCancel(ctx)
	listener := api.NewAgentListenerForTest(api.AgentListenerFieldsForTest{S: s, Ctx: ctx, Cancel: cancel, Closed: make(chan struct{}),
		Slots: make(chan struct{}, apiMoveGoing.GoingCallSlots), Plans: true, DecisionTime: apiMoveGoing.GoingPlannerDecisionTimeForTest})
	apiMoveGoing.AgentListenerLeaseSlotsForTest(listener).Store(goingagent.RunSlots)
	agent := &goingagent.Agent{Wire: listenerWire{a: listener}, Log: api.ServerLogForTest(s), Instance: "planner", Catalogue: &s.GoingAPI,
		Clock: api.ServerDepsForTest(s).Clock}
	agent.Writer, agent.Proser = depsWriter{s}, depsProser{s}
	return agent, listener
}

// depsWriter writes with the server's writer as it is at the call, so that a test may set the
// writer after it made the agent.
type depsWriter struct{ s *api.ServerForTest }

func (d depsWriter) Write(ctx context.Context, bound changeplan.Bound, system, input string) (changeplan.Written, error) {
	writer := api.ServerDepsForTest(d.s).ChangeWriter
	if writer == nil {
		return changeplan.Written{}, &agentwire.Error{Code: apicode.AgentCallRefused.FrameName(), Message: "no writing model is configured"}
	}
	return writer.Write(ctx, bound, system, input)
}

// depsProser streams an answer with the server's answerer as it is at the call, and writes it with
// the server's writer where the answerer does not stream.
type depsProser struct{ s *api.ServerForTest }

func (d depsProser) Prose(ctx context.Context, bound going.Bound, system, input string, onText func(string) error) (going.Prosed, error) {
	if proser, streams := api.ServerDepsForTest(d.s).Answerer.(goingagent.Proser); streams {
		return proser.Prose(ctx, bound, system, input, onText)
	}
	written, err := depsWriter(d).Write(ctx, bound, system, input)
	return going.Prosed{Words: written.Words, Tokens: written.Tokens, Paced: written.Paced}, err
}

func stopInTest(a *apiMoveGoing.AgentListener) {
	a.Cancel()
	apiMoveGoing.AgentListenerCallsForTest(a).Wait()
}
