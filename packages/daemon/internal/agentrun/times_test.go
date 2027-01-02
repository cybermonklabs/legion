package agentrun_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func (v *viewer) times() (lines []string) {
	v.r.t.Helper()
	var part legionacp.SessionHistoryResult[struct {
		Update struct {
			Kind    string `json:"sessionUpdate"`
			Status  string `json:"status"`
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"update"`
		Meta struct {
			At int64 `json:"dev.theorem.legion/at"`
		} `json:"_meta"`
	}]
	v.call(&part, legionacp.MethodSessionHistory, map[string]any{"sessionId": v.r.opened, "from": 1, "to": v.last})
	for _, line := range part.Updates {
		if kind := line.Update.Kind; slices.Contains([]string{"user_message_chunk", "agent_message_chunk", "tool_call", "tool_call_update"}, kind) {
			lines = append(lines, came(kind, line.Update.Status+line.Update.Content.Text, line.Meta.At))
		}
	}
	return lines
}

func came(kind, text string, at int64) string { return fmt.Sprintf("%s %s at %d", kind, text, at) }

func TestEachLineKeepsItsTimeOverANewStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		var want []string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			saved := func(kind, text string) {
				want = append(want, came(kind, text, time.Now().UnixMilli()))
				time.Sleep(time.Minute)
			}
			turn.Show()
			saved("user_message_chunk", "Do it.")
			turn.Say("I look.")
			saved("agent_message_chunk", "I look.")
			call := turn.Call("true")
			saved("tool_call", "pending")
			turn.Answer(call)
			saved("tool_call_update", "completed")
			turn.Say("I go on.")
			saved("agent_message_chunk", "I go on.")
			turn.ShowSteered(<-turn.Steers())
			saved("user_message_chunk", "Use main.")
			turn.Say("Done.")
			saved("agent_message_chunk", "Done.")
			return agentruntest.Outcome{}
		}
		writer := r.viewAs(ana, "write")
		writer.prompt("m-1", "Do it.")
		pass(90 * time.Second)
		writer.steer("m-2", "Use main.", legionacp.OutcomeInjected)
		pass(time.Hour)
		for range 2 {
			r.dies()
			wantLines(t, r.view("watch").times(), want...)
			pass(time.Hour)
		}
	})
}

func TestALineThatIsSavedWithoutATimeHasNone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := steered(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			time.Sleep(time.Minute)
			turn.Say("Done.")
			return agentruntest.Outcome{}
		}
		went := time.Now().UnixMilli()
		r.viewAs(ana, "write").prompt("m-1", "Do it.")
		pass(time.Hour)
		file := filepath.Join(r.agent.ConfigDir, "projects", "-scripted", r.opened+".jsonl")
		saved, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		times := regexp.MustCompile(`"timestamp":"[^"]*",?`)
		if !times.Match(saved) {
			t.Fatalf("the saved conversation has no time:\n%s", saved)
		}
		if err := os.WriteFile(file, times.ReplaceAll(saved, nil), 0o600); err != nil {
			t.Fatal(err)
		}
		r.dies()
		wantLines(t, r.view("watch").times(), came("user_message_chunk", "Do it.", went), came("agent_message_chunk", "Done.", 0))
	})
}
