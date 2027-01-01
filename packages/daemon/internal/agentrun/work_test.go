package agentrun_test

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

// The log of the agent's pod says what an agent of the launcher does, in the words that the worker shim uses there.
// A call that the program tells again, and what it says while it opens the old conversation, is no new work.
func TestTheHostHearsOfEachTurnAndToolCallOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		work := &logged{}
		r.settings.Work = func(line string) { _, _ = work.Write([]byte(line + "\n")) }
		wantWork := func(want ...string) {
			t.Helper()
			if got := strings.Split(strings.TrimSuffix(work.String(), "\n"), "\n"); !slices.Equal(got, want) {
				t.Fatalf("the host heard %q, want %q", got, want)
			}
		}
		runs := 0
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			if runs++; runs > 1 {
				return turn.Reply("Done.")
			}
			call := turn.Call("ls")
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": call, "status": "in_progress", "kind": "execute", "title": "ls"})
			turn.Answer(call)
			r.agent.Send(map[string]any{"sessionUpdate": "tool_call", "toolCallId": "no-kind", "title": "a\nlong " + strings.Repeat("title ", 20)})
			turn.Answer("no-kind")
			return turn.Reply("Listed.")
		}
		r.launch()
		r.turn("m1", "List.").next()
		pass(time.Minute)
		first := []string{"agent_start", `tool_execution_start execute "Terminal"`,
			`tool_execution_start other "a\nlong ` + strings.Repeat("title ", 12) + `…"`, "agent_end end_turn"}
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
