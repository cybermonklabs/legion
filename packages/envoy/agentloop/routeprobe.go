package agentloop

import (
	"context"
	"encoding/json"
	"slices"
	"time"
)

// The tools ProbeToolChanges offers: the prompt asks for ProbeTool, and the allowlist call allows
// only ProbeOtherTool.
const (
	ProbeTool      = "get_weather"
	ProbeOtherTool = "get_time"
)

// ToolChangeProbe is what three calls to one route found about limiting its tools without
// changing its tools array: a call that may call any tool, one whose tool choice is none, and
// one whose tool change allows only ProbeOtherTool (allowed_tools on an OpenAI API).
type ToolChangeProbe struct {
	Unrestricted, None, Allowlist ProbeOutcome
}

// ProbeOutcome is one probe call's result: the tools its reply called, or the fault, HTTP status
// and detail of a call that got no reply.
type ProbeOutcome struct {
	Called []string
	Fault  Fault
	Status int
	Detail string
}

// ToolChanges reports whether the route takes tool changes, so a deployment may set
// Model.ToolChanges for it: its unrestricted call called ProbeTool, which shows the probe can see
// a call, its none call called no tool, and the route accepted the allowlist call and called no
// tool outside it. A route that rejects allowed_tools, as the gateway's openai-chat routes for
// Kimi K3.1 Pro and Gemini 4 Neon do, takes none, whatever its none call did.
func (p ToolChangeProbe) ToolChanges() bool {
	sees := p.Unrestricted.Fault == "" && slices.Contains(p.Unrestricted.Called, ProbeTool)
	suppresses := p.None.Fault == "" && len(p.None.Called) == 0
	allows := p.Allowlist.Fault == "" && !slices.ContainsFunc(p.Allowlist.Called, func(name string) bool { return name != ProbeOtherTool })
	return sees && suppresses && allows
}

// ProbeToolChanges makes the three calls of a ToolChangeProbe to model, each within limit.
func ProbeToolChanges(ctx context.Context, model Model, limit time.Duration) (ToolChangeProbe, error) {
	return probeToolChanges(ctx, probeRequest(model, limit))
}

func probeRequest(model Model, limit time.Duration) CallRequest {
	tools := []ToolSpec{
		{Name: ProbeTool, Description: "Returns the weather of a city.",
			Schema: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}},"required":["city"]}`)},
		{Name: ProbeOtherTool, Description: "Returns the time in a time zone.",
			Schema: json.RawMessage(`{"type":"object","properties":{"zone":{"type":"string"}},"required":["zone"]}`)},
	}
	ask := Message{Role: User, Blocks: []Block{{Kind: TextBlock, Text: "What is the weather in Paris? Call get_weather to find out."}}}
	return CallRequest{Model: model, System: "You answer with tools.", Input: []Message{ask}, Tools: tools, OutputTokens: 1024, Time: limit}
}

func probeToolChanges(ctx context.Context, req CallRequest) (ToolChangeProbe, error) {
	var p ToolChangeProbe
	for _, probe := range []struct {
		out  *ProbeOutcome
		edit func(*CallRequest)
	}{
		{&p.Unrestricted, func(*CallRequest) {}},
		{&p.None, func(r *CallRequest) { r.ToolChoice = ToolChoice{Type: ToolChoiceNone} }},
		{&p.Allowlist, func(r *CallRequest) {
			r.Model.ToolChanges = true
			r.ToolChanges = []ToolChange{{After: 0, Allowed: []string{ProbeOtherTool}}}
		}},
	} {
		r := req
		probe.edit(&r)
		result, err := Call(ctx, r)
		if err != nil {
			return p, err
		}
		*probe.out = ProbeOutcome{Fault: result.Fault, Status: result.Status, Detail: result.Detail}
		for _, b := range result.Step.Blocks {
			if b.Kind == ToolCallBlock {
				probe.out.Called = append(probe.out.Called, b.Name)
			}
		}
	}
	return p, nil
}
