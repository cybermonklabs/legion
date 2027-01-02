//go:build testhooks

package acpview

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/cybermonklabs/legion/dispatch/internal/agentstream"
)

func TestTheFramesOfToolCalls(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../../../contracts/fixtures/acp-tool-calls.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Calls []struct {
			Name   string            `json:"name"`
			Loaded bool              `json:"loaded"`
			Lines  []json.RawMessage `json:"lines"`
			Frames []json.RawMessage `json:"frames"`
		} `json:"calls"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Calls) == 0 {
		t.Fatal("the fixture has no calls")
	}
	for _, each := range fixture.Calls {
		t.Run(each.Name, func(t *testing.T) {
			t.Parallel()
			l := startLauncher(t)
			if !each.Loaded {
				l.say(programSession, turnStarted("t1"))
			}
			for _, line := range each.Lines {
				if each.Loaded {
					l.load(compact(t, line))
				} else {
					l.say(programSession, compact(t, line))
				}
			}
			if turn := l.runningTurn(); turn != "" {
				l.say(programSession, turnEnded(turn, "end_turn"))
			}
			var got []string
			for _, frame := range watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames {
				var kind struct {
					Kind string `json:"kind"`
				}
				if err := json.Unmarshal(frame, &kind); err != nil {
					t.Fatal(err)
				}
				if kind.Kind == "message" || kind.Kind == "tool-result" {
					got = append(got, string(frame))
				}
			}
			want := make([]string, len(each.Frames))
			for i, frame := range each.Frames {
				want[i] = compact(t, frame)
			}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("the frames are\n[%s]\nwant\n[%s]", strings.Join(got, ","), strings.Join(want, ","))
			}
		})
	}
}

func compact(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var text bytes.Buffer
	if err := json.Compact(&text, raw); err != nil {
		t.Fatal(err)
	}
	return text.String()
}

func edited(before, after string) string {
	return fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"Edit","kind":"edit","status":"completed","content":[{"type":"diff","path":"a.txt","oldText":%s,"newText":%s}]}`,
		quote(before), quote(after))
}

func TestADiffStaysWithinThePagesLimits(t *testing.T) {
	t.Parallel()
	const lines = 500
	added := func(line string) string { return edited("", strings.Repeat(line+"\n", lines)) }
	place := `{"path":"a.txt","line":9007199254740000}`
	change := `{"type":"diff","path":"a.txt","oldText":"","newText":"x"}`
	for name, edit := range map[string]string{
		"many lines":                   added("x"),
		"long lines":                   added(strings.Repeat("x", 3000)),
		"characters of three bytes":    added(strings.Repeat("界", 39)),
		"characters written as escape": added(strings.Repeat("\x01", 39)),
		"many changes far down a file": fmt.Sprintf(
			`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"Edit","kind":"edit","status":"completed","locations":[%s%s],"content":[%s%s]}`,
			place, strings.Repeat(","+place, lines-1), change, strings.Repeat(","+change, lines-1)),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := startLauncher(t)
			l.say(programSession, turnStarted("t1"), edit, turnEnded("t1", "end_turn"))
			var shown struct {
				Result struct {
					View json.RawMessage `json:"view"`
				} `json:"result"`
			}
			for _, frame := range watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames {
				if bytes.Contains(frame, []byte(`"kind":"tool-result"`)) {
					if err := json.Unmarshal(frame, &shown); err != nil {
						t.Fatal(err)
					}
				}
			}
			var view struct {
				Diff struct {
					Omitted int `json:"omitted"`
					Files   []struct {
						Hunks []struct {
							Lines []struct {
								Text string `json:"text"`
							} `json:"lines"`
						} `json:"hunks"`
					} `json:"files"`
				} `json:"diff"`
			}
			if err := json.Unmarshal(shown.Result.View, &view); err != nil {
				t.Fatalf("the view %.200s: %v", shown.Result.View, err)
			}
			count, chars := 0, 0
			for _, file := range view.Diff.Files {
				for _, hunk := range file.Hunks {
					for _, l := range hunk.Lines {
						count++
						chars += len(utf16.Encode([]rune(l.Text)))
					}
				}
			}
			if count == 0 || count > 400 || chars > 16_000 || len(shown.Result.View) > 32<<10 {
				t.Errorf("a diff of %d lines with %d characters in %d bytes", count, chars, len(shown.Result.View))
			}
			if count+view.Diff.Omitted != lines {
				t.Errorf("%d lines are shown and %d are said to be left out, of %d", count, view.Diff.Omitted, lines)
			}
		})
	}
}

func TestAnUnfinishedCallOfALoadedConversationDoesNotRun(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.load(person("d1", "Build it."), asked("before"))
	l.say(programSession, turnStarted("t1"), asked("now"))
	shown := newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames)
	got := map[string]string{}
	for _, row := range shown.rows {
		for _, part := range row.Message.Parts {
			if part.Type == "tool-call" {
				got[part.ID] = fmt.Sprint(part.Status, " ", part.StartedAt)
			}
		}
	}
	if want := fmt.Sprint(" ", logStart+4*10); got["before"] != "incomplete 0" || got["now"] != want {
		t.Errorf("the calls are %q, want the first one incomplete without a time, and the second one %q", got, want)
	}
}

func TestAnOutputBesideAnExitCodeIsKept(t *testing.T) {
	t.Parallel()
	for raw, want := range map[string]string{
		`{"exit_code":0}`:                      "",
		`{"exit_code":0,"stdout":"kept text"}`: "{\n  \"exit_code\": 0,\n  \"stdout\": \"kept text\"\n}",
	} {
		if _, words := readToolOutput(update{RawOutput: json.RawMessage(raw)}, true); words != want {
			t.Errorf("the output %s is shown as %q, want %q", raw, words, want)
		}
	}
}
