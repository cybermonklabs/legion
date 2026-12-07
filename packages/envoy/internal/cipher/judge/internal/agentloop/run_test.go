package agentloop

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
)

// A request the loop cannot run at all is an error rather than a fault: nothing comes back in the
// result and no model call is made.
func TestARequestTheLoopCannotRunIsAnError(t *testing.T) {
	t.Parallel()
	s := newStandIn(t)
	for _, c := range []struct {
		name   string
		change func(*Request)
	}{
		{name: "no time bound", change: func(r *Request) { r.Bounds.Time = 0 }},
		{name: "no call bound", change: func(r *Request) { r.Bounds.Calls = 0 }},
		{name: "no output token bound", change: func(r *Request) { r.Bounds.OutputTokens = 0 }},
		{name: "an endpoint that reads no token", change: func(r *Request) { r.Model.Endpoint.Token = nil }},
		{name: "no model", change: func(r *Request) { r.Model.ID = "" }},
		{name: "a tool with no name", change: func(r *Request) { r.Tools[0].Name = "" }},
		{name: "a tool that runs nothing", change: func(r *Request) { r.Tools[0].Run = nil }},
		{name: "a tool registered twice", change: func(r *Request) { r.Tools = append(r.Tools, r.Tools[0]) }},
		{name: "a protocol the loop makes no run on", change: func(r *Request) { r.Model.Endpoint.Kind = SystemOne }},
		{name: "a history block the protocol cannot carry", change: func(r *Request) {
			r.History = []Message{{Role: Assistant, Blocks: []Block{{Kind: ToolResultBlock, ToolCallID: "toolu_1", Name: toolName}}}}
		}},
		{name: "a final that is no JSON schema", change: func(r *Request) { r.Final = json.RawMessage(`{"type":"object","properties":5}`) }},
		{name: "a check with no final to read", change: func(r *Request) { r.Check, r.AskAgain = refuseEmptyAnswer, 1 }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFixture(t, s, AnthropicMessages, 1)
			c.change(&f.req)
			result, err := Run(context.Background(), f.req)
			if err == nil {
				t.Fatalf("the request ran, with result %+v", result)
			}
			if !reflect.DeepEqual(result, Result{}) {
				t.Errorf("the result is %+v, want nothing", result)
			}
		})
	}
	if n := len(s.requests()); n != 0 {
		t.Errorf("%d model calls were made, want none", n)
	}
}
