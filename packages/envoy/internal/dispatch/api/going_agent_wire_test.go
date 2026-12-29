package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

// listenerWire reaches an AgentListener in this process, as the agent process reaches it over the
// socket, so that a test drives the planner without starting a second process.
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

func (l listenerWire) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	answer, refusal := l.a.call(ctx, request)
	return answer, wireError(refusal)
}

func (l listenerWire) End(ctx context.Context, request agentwire.EndRequest) error {
	_, refusal := l.a.end(ctx, request)
	return wireError(refusal)
}

// agentOf builds the listener the agent process talks to, and an agent that talks to it in this
// process.
func (s *server) agentOf(ctx context.Context) (*goingagent.Agent, *AgentListener) {
	listener := &AgentListener{s: s, ctx: ctx, cancel: func() {}, slots: make(chan struct{}, goingCallSlots),
		decisionTime: goingAgentDecisionTime}
	listener.leaseSlots.Store(goingagent.RunSlots)
	return &goingagent.Agent{Wire: listenerWire{a: listener}, Log: s.log(), Instance: "planner"}, listener
}

// readyToWork says hello for the agent and makes the hold of its leases, as the start of
// Agent.Run does, so that a test can hand the agent one claimed run without running the loop.
func readyToWork(t *testing.T, agent *goingagent.Agent) {
	t.Helper()
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if err := agent.Run(stopped); err != nil {
		t.Fatalf("the agent says hello: %v", err)
	}
}
