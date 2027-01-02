package ohmypi_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func TestCallSaysWhatOhMyPiTellsOfATool(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		update string
		want   agentrun.ToolCall
	}{
		"a command": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"bash","title":"$ make","kind":"execute","status":"pending","rawInput":{"command":"make"}}`,
			agentrun.ToolCall{Name: "bash"},
		},
		"a command with a limit": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"bash","rawInput":{"command":"make","timeout":360}}`,
			agentrun.ToolCall{Name: "bash", Deadline: 6 * time.Minute},
		},
		"a command without an end": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"bash","rawInput":{"command":"make","timeout":0}}`,
			agentrun.ToolCall{Name: "bash"},
		},
		"a limit that Oh My Pi lowers": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"bash","rawInput":{"command":"make","timeout":1e300}}`,
			agentrun.ToolCall{Name: "bash", Deadline: time.Hour},
		},
		"a negative limit": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"bash","rawInput":{"command":"make","timeout":-5}}`,
			agentrun.ToolCall{Name: "bash"},
		},
		"a service until it is ready": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"bash","rawInput":{"command":"serve","name":"web","ready":{"port":8080,"timeout":90.5}}}`,
			agentrun.ToolCall{Name: "bash", Deadline: 90500 * time.Millisecond},
		},
		"code": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"eval","rawInput":{"language":"py","code":"agent()","timeout":600}}`,
			agentrun.ToolCall{Name: "eval", Waits: true, Deadline: 10 * time.Minute},
		},
		"a subagent": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"task","title":"Look","kind":"other","rawInput":{"context":"","tasks":[{"task":"Look."}]}}`,
			agentrun.ToolCall{Name: "task", Waits: true},
		},
		"a wait for a job": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"wait","title":"wait","kind":"other","rawInput":{}}`,
			agentrun.ToolCall{Name: "wait", Waits: true},
		},
		"a tool with a limit in another unit": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"query","rawInput":{"timeout":5000}}`,
			agentrun.ToolCall{Name: "query"},
		},
		"another form of input": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"bash","rawInput":"make"}`,
			agentrun.ToolCall{Name: "bash"},
		},
		"progress": {
			`{"sessionUpdate":"tool_call_update","toolCallId":"call_1","status":"in_progress","rawOutput":{"details":{"async":{"state":"running"}}}}`,
			agentrun.ToolCall{},
		},
	} {
		if got := prepare(t).Call(acpclient.Update{Raw: json.RawMessage(`{"sessionId":"s-1","update":` + tc.update + `}`)}); got != tc.want {
			t.Errorf("%s says %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestACallOfOhMyPiIsCancelledByItsNameAndNoWaitBeforeIt(t *testing.T) {
	t.Parallel()
	program, _ := inTheDatabase(t, nil)
	agent := &agentruntest.Agent{ConfigDir: t.TempDir()}
	agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
		turn.Show()
		if turn.Text() != "What is the role word?" {
			return agentruntest.Outcome{}
		}
		for _, tool := range []string{"wait", "lookup"} {
			agent.Send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": tool, "name": tool, "title": tool, "kind": "other", "status": "pending", "rawInput": map[string]any{}})
		}
		return turn.Hold()
	}
	agent.Put(conversation, "an old message")
	end := run(t, program, agent, agentrun.CallLimits{Tool: 100 * time.Millisecond, Wait: time.Hour})
	if over := end.Overdue; end.Reason != launcherwire.EndReasonInterrupted || over == nil || over.ID != "lookup" || over.Name != "lookup" {
		t.Errorf("the turn ended as %+v with the call %+v, want it interrupted for the call of lookup", end, over)
	}
}
