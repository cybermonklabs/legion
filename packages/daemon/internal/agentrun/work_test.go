package agentrun_test

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
)

func hearWork(t *testing.T, r *rig) (wantWork func(want ...string)) {
	t.Helper()
	work := &logged{}
	r.settings.Work = func(line string) { _, _ = work.Write([]byte(line + "\n")) }
	return func(want ...string) {
		t.Helper()
		if got := strings.Split(strings.TrimSuffix(work.String(), "\n"), "\n"); !slices.Equal(got, want) {
			t.Fatalf("the host heard %q, want %q", got, want)
		}
	}
}

func TestTheHostHearsOfEachTurnAndToolCallOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		wantWork := hearWork(t, r)
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if runs++; runs > 1 {
				return turn.Reply("Done.")
			}
			call := turn.Call("ls")
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": call, "status": "in_progress", "kind": "execute", "title": "ls"})
			turn.Answer(call)
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "no-kind", "title": "a\nplanner: agent_start"})
			turn.Answer("no-kind")
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "strange-kind", "kind": "read\nplanner: agent_start", "title": "b"})
			turn.Answer("strange-kind")
			return turn.Reply("Listed.")
		}
		r.launch()
		r.turn("m1", "List.").next()
		pass(time.Minute)
		first := []string{"agent_start", "tool_execution_start execute", "tool_execution_start other", "tool_execution_start other", "agent_end end_turn"}
		wantWork(first...)

		if err := r.end(); err != nil {
			t.Fatal(err)
		}
		r.launch()
		pass(time.Minute)
		wantWork(first...)
		r.turn("m2", "Again.").next()
		pass(time.Minute)
		wantWork(append(first, "agent_start", "agent_end end_turn")...)
	})
}

func TestTheHostHearsOnlyAKnownReasonForTheEndOfATurn(t *testing.T) {
	t.Parallel()
	for stop, want := range map[acp.StopReason]string{
		acp.StopReasonMaxTokens:               "agent_end max_tokens",
		acp.StopReasonRefusal:                 "agent_end refusal",
		legionacp.StopReasonFailed:            "agent_end _failed",
		legionacp.StopReasonInterrupted:       "agent_end _interrupted",
		"end_turn\nplanner: agent_start":      "agent_end _other",
		"what the prompt said, word for word": "agent_end _other",
	} {
		t.Run(string(stop), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t)
				wantWork := hearWork(t, r)
				r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
					turn.Show()
					return agentruntest.Outcome{Stop: stop}
				}
				r.launch()
				r.turn("m1", "Go.").next()
				pass(time.Minute)
				wantWork("agent_start", want)
			})
		})
	}
}

func TestTheHostHearsNothingOfAnUpdateThatTheLibraryDoesNotKnow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		wantWork := hearWork(t, r)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			r.agent.Send(map[string]any{"sessionUpdate": "something_new", "value": 1})
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": 7, "title": []string{"no", "title"}})
			return turn.Reply("Done.")
		}
		r.launch()
		r.turn("m1", "Go.").next()
		pass(time.Minute)
		wantWork("agent_start", "agent_end end_turn")
	})
}

func TestTheHostHearsNothingOfTheCallsOfASubagent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		wantWork := hearWork(t, r)
		call := func(id string) map[string]any {
			return map[string]any{"sessionUpdate": "tool_call", "toolCallId": id, "status": "pending", "kind": "execute", "title": id}
		}
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			r.agent.Send(call("c1"))
			r.agent.SendFrom(r.opened+":subagent:1", call("c2"))
			marked := call("c3")
			marked["_meta"] = map[string]any{"claudeCode": map[string]any{"parentToolUseId": "c1"}}
			r.agent.Send(marked)
			turn.Close("c1")
			return turn.Reply("Done.")
		}
		r.launch()
		r.turn("m1", "Explore.").next()
		pass(time.Minute)
		wantWork("agent_start", "tool_execution_start execute", "agent_end end_turn")
	})
}

func TestTheHostHearsOfOneEndWhileTheJournalCannotBeWritten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		wantWork := hearWork(t, r)
		finish := make(chan struct{})
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			turn.Until(finish)
			return agentruntest.Outcome{}
		}
		r.launch()
		r.turn("m1", "Go.").next()
		back := r.journalAway()
		close(finish)
		pass(time.Minute)
		wantWork("agent_start", "agent_end end_turn")
		back()
		pass(time.Hour)
		wantWork("agent_start", "agent_end end_turn")
	})
}
