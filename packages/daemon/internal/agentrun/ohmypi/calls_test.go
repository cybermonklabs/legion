package ohmypi_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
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
		"a message to another agent": {
			`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"write","title":"write: agent://Reader","kind":"other","status":"pending","rawInput":{"path":"agent://Reader"}}`,
			agentrun.ToolCall{Name: "write"},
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

func TestTheCallsOfTheLastTurnWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	for way, open := range ways {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			program, keep := open(t)
			want := func(when string, calls ...journal.Call) {
				t.Helper()
				if got, err := program.Unanswered(conversation); err != nil || !slices.Equal(got, calls) {
					t.Errorf("%s: the calls without an answer are %+v (%v), want %+v", when, got, err, calls)
				}
			}
			called := func(reason string, calls ...string) string {
				return fmt.Sprintf(`{"type":"message","id":"b1","message":{"role":"assistant","content":[{"type":"text","text":"I look."},%s],"stopReason":%q}}`,
					strings.Join(calls, ","), reason)
			}
			answered := func(call string) string {
				return fmt.Sprintf(`{"type":"message","id":"b2","message":{"role":"toolResult","toolCallId":%q,"toolName":"bash","content":[{"type":"text","text":"done"}]}}`, call)
			}
			want("no conversation")
			keep(question, called("toolUse", `{"type":"toolCall","id":"call_1","name":"bash","arguments":{"command":"ls"}}`), answered("call_1"))
			want("each call has its answer")
			keep(called("toolUse",
				`{"type":"toolCall","id":"call_2","name":"bash","arguments":{"command":": send; sleep 240","timeout":300,"i":"Send the report"}}`,
				`{"type":"toolCall","id":"call_3","name":"write","arguments":{"path":"agent://Reader","content":"Read it."}}`,
				`{"type":"toolCall","id":"call_4","name":"task","arguments":{"tasks":[],"i":"Look around"}}`,
				`{"type":"toolCall","id":"call_5","name":"wait","arguments":{}}`))
			send, tell := journal.Call{ID: "call_2", Title: "$ : send; sleep 240"}, journal.Call{ID: "call_3", Title: "write: agent://Reader"}
			look, pause := journal.Call{ID: "call_4", Title: "Look around"}, journal.Call{ID: "call_5", Title: "wait"}
			want("four calls run", send, tell, look, pause)
			keep(answered("call_3"), answered("call_5"))
			want("two of them ended", send, look)
			keep(steered)
			want("a later message came")
			keep(called("aborted", `{"type":"toolCall","id":"call_6","name":"bash","arguments":{"command":"rm"}}`))
			want("the answer of the model broke off")
		})
	}
}
