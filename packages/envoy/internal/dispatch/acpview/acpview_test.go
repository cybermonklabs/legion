//go:build testhooks

package acpview

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/testwait"
)

const ana = "person:ana@example.com"

func quote(words string) string {
	quoted, _ := json.Marshal(words)
	return string(quoted)
}

func text(kind, message, words string) string {
	return fmt.Sprintf(`{"sessionUpdate":%q,"messageId":%q,"content":{"type":"text","text":%s}}`, kind, message, quote(words))
}

func said(message, words string) string    { return text("agent_message_chunk", message, words) }
func thought(message, words string) string { return text("agent_thought_chunk", message, words) }

func person(delivery, words string) string {
	return fmt.Sprintf(`{"sessionUpdate":"user_message_chunk","messageId":%q,"content":{"type":"text","text":%s},"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"}}`, delivery, quote(words))
}

func turnStarted(turn string) string {
	return fmt.Sprintf(`{"sessionUpdate":"_turn_started","turn":%q}`, turn)
}

func turnEnded(turn, reason string) string {
	return fmt.Sprintf(`{"sessionUpdate":"turn_complete","stopReason":%q,"_meta":{"dev.theorem.legion/turn":%q}}`, reason, turn)
}

var claudeTurn = []string{
	turnStarted("t1"),
	person("d1", "List the files."),
	thought("msg_1", "I should "),
	thought("msg_1", "look."),
	said("msg_1", "Looking"),
	said("msg_1", " now."),
	`{"_meta":{"claudeCode":{"toolName":"Bash"}},"toolCallId":"toolu_1","sessionUpdate":"tool_call","name":"Bash","rawInput":{},"status":"pending","title":"Terminal","kind":"execute","content":[]}`,
	`{"_meta":{"claudeCode":{"toolName":"Bash"}},"toolCallId":"toolu_1","sessionUpdate":"tool_call_update","rawInput":{"command":"ls","description":"List"},"title":"ls","kind":"execute","content":[{"type":"content","content":{"type":"text","text":"List"}}]}`,
	`{"_meta":{"claudeCode":{"toolResponse":{"stdout":"a\nb"},"toolName":"Bash"}},"toolCallId":"toolu_1","sessionUpdate":"tool_call_update"}`,
	"{\"_meta\":{\"claudeCode\":{\"toolName\":\"Bash\"}},\"toolCallId\":\"toolu_1\",\"sessionUpdate\":\"tool_call_update\",\"status\":\"completed\",\"rawOutput\":\"a\\nb\",\"content\":[{\"type\":\"content\",\"content\":{\"type\":\"text\",\"text\":\"```console\\na\\nb\\n```\"}}]}",
	`{"sessionUpdate":"usage_update","used":19820,"size":1000000,"_meta":{"_claude/model":"claude-x"}}`,
	said("msg_2", "Two files."),
	turnEnded("t1", "end_turn"),
}

const claudeShown = `
user (message d1) (user ana@example.com)
  text: List the files.
assistant
  reasoning: I should look.
  text: Looking now.
  Bash { "command": "ls", "description": "List" } "ls"
assistant
  text: Two files.
result toolu_1 ok: a⏎b
`

var codexTurn = []string{
	turnStarted("t1"),
	person("d1", "Run it."),
	thought("rs_1", "Plan."),
	said("item_1", "Running."),
	`{"sessionUpdate":"tool_call","toolCallId":"call_1","name":"exec_command","kind":"execute","title":"echo one two","status":"in_progress","content":[{"type":"terminal","terminalId":"call_1"}],"rawInput":{"command":"/bin/bash -lc 'echo one two'","cwd":"/w"},"_meta":{"terminal_info":{"cwd":"/w","terminal_id":"call_1"}}}`,
	`{"sessionUpdate":"tool_call_update","toolCallId":"call_1","_meta":{"terminal_output_delta":{"data":"one ","terminal_id":"call_1"}}}`,
	`{"sessionUpdate":"tool_call_update","toolCallId":"call_1","_meta":{"terminal_output_delta":{"data":"two\n","terminal_id":"call_1"}}}`,
	`{"sessionUpdate":"tool_call_update","toolCallId":"call_1","status":"completed","_meta":{"terminal_exit":{"exit_code":0,"signal":null,"terminal_id":"call_1"}}}`,
	said("item_2", "Done."),
	turnEnded("t1", "end_turn"),
}

const codexShown = `
user (message d1) (user ana@example.com)
  text: Run it.
assistant
  reasoning: Plan.
  text: Running.
  exec_command { "command": "/bin/bash -lc 'echo one two'", "cwd": "/w" } "echo one two"
assistant
  text: Done.
result call_1 ok: one two⏎
`

var ompTurn = []string{
	turnStarted("t1"),
	person("d1", "Read both."),
	thought("m1", "Two reads."),
	`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"read","title":"Read a","kind":"read","status":"pending","rawInput":{"path":"a"}}`,
	`{"sessionUpdate":"tool_call","toolCallId":"c2","name":"read","title":"Read b","kind":"read","status":"pending","rawInput":{"path":"b"}}`,
	`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"in_progress","rawOutput":{"content":[{"type":"text","text":""}],"details":{}}}`,
	`{"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"failed","rawOutput":{"content":[{"type":"text","text":"no such file"}],"isError":true},"content":[{"type":"content","content":{"type":"text","text":"no such file"}}]}`,
	`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","rawOutput":{"content":[{"type":"text","text":"1:alpha"}],"details":{}},"content":[{"type":"content","content":{"type":"text","text":"1:alpha"}}]}`,
	said("m2", "Only "), said("m2", "a."),
	turnEnded("t1", "end_turn"),
}

const ompShown = `
user (message d1) (user ana@example.com)
  text: Read both.
assistant
  reasoning: Two reads.
  read { "path": "a" } "Read a"
  read { "path": "b" } "Read b"
assistant
  text: Only a.
result c1 ok: 1:alpha
result c2 failed: no such file
`

func TestAPageShowsATurnOfEachProgram(t *testing.T) {
	t.Parallel()
	for _, program := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"Claude Code", claudeTurn, claudeShown},
		{"Codex", codexTurn, codexShown},
		{"Oh My Pi", ompTurn, ompShown},
	} {
		t.Run(program.name+" before the page opens", func(t *testing.T) {
			l := startLauncher(t)
			l.say(programSession, program.lines...)
			replay := watch(t, newSource(t, l, agentstream.NewMemory())).replay()
			newScreen(t).apply(replay.Frames).want(program.want)
			if replay.Earlier != nil || !replay.fromTheStart {
				t.Error("the page has the whole conversation, and the replay does not say so")
			}
			if replay.Conversation.ID == "" {
				t.Error("the replay names no conversation, so a page cannot see that the program started again")
			}
		})
		t.Run(program.name+" while the page is open", func(t *testing.T) {
			l := startLauncher(t)
			l.say(programSession, program.lines[0])
			v := watch(t, newSource(t, l, agentstream.NewMemory()))
			page := newScreen(t).apply(v.replay().Frames)
			before := page.seqs["turn"]
			l.say(programSession, program.lines[1:]...)
			v.waitFor("the page shows the end of the turn", page, func() bool {
				return page.seqs["turn"] > before && page.state["turn"]["running"] == false
			})
			page.want(program.want)
		})
	}
}

func TestARowGrowsWhileTheModelWrites(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	l.say(programSession, turnStarted("t1"), said("m1", "Hel"))
	page := newScreen(t).apply(v.replay().Frames)
	page.want("assistant (streaming)\n  text: Hel")
	if page.state["turn"]["running"] != true || page.state["turn"]["turnId"] != "t1" || page.state["turn"]["stoppable"] != true {
		t.Errorf("turn = %v", page.state["turn"])
	}
	l.say(programSession, said("m1", "lo."))
	v.waitFor("the row has the new words", page, func() bool { return strings.Contains(page.text(), "Hello.") })
	l.say(programSession, turnEnded("t1", "end_turn"))
	v.waitFor("the row ends with the turn", page, func() bool { return !strings.Contains(page.text(), "streaming") })
}

func TestAMessageDuringAReplyLeavesTheReplyWhole(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), said("m1", "One "), person("d2", "Be short."), said("m1", "two."), said("m2", "Yes."))
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
assistant
  text: One two.
user (message d2) (user ana@example.com)
  text: Be short.
assistant (streaming)
  text: Yes.`)
}

func TestWhoWroteAMessage(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.load(`{"sessionUpdate":"user_message_chunk","messageId":"own-1","content":{"type":"text","text":"Loaded."},"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com","dev.theorem.legion/deliveryId":"d0"}}`)
	l.say(programSession,
		`{"sessionUpdate":"user_message_chunk","messageId":"x1","content":{"type":"text","text":"Do the task."},"_meta":{"dev.theorem.legion/actingFor":"legion"}}`,
		`{"sessionUpdate":"user_message_chunk","messageId":"x2","content":{"type":"text","text":"Are you done?"},"_meta":{"dev.theorem.legion/actingFor":"agent:7d1c"}}`,
		`{"sessionUpdate":"user_message_chunk","messageId":"x3","content":{"type":"text","text":"Typed."}}`,
	)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
user (message d0) (user ana@example.com)
  text: Loaded.
user (message x1) (system Legion)
  text: Do the task.
user (message x2) (session 7d1c)
  text: Are you done?
user (system Unknown writer)
  text: Typed.`)
}

func TestANoteAndTheMessageThatItWentWithAreTwoRows(t *testing.T) {
	t.Parallel()
	sent := func(message int, words, writer, delivery string) string {
		return fmt.Sprintf(`{"sessionUpdate":"user_message_chunk","messageId":"own-%d","content":{"type":"text","text":%q},"_meta":{"dev.theorem.legion/actingFor":%q,"dev.theorem.legion/deliveryId":%q}}`,
			message, words, writer, delivery)
	}
	const ana = "person:ana@example.com"
	for name, tc := range map[string]struct{ writer, delivery, want string }{
		"a note of Legion":     {"legion", "n", "user (message n0) (system Legion)"},
		"a note of no writer":  {"", "", "user (system Unknown writer)"},
		"a note of the writer": {ana, "n", "user (message n0) (user ana@example.com)"},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			both := func(i int) {
				delivery := tc.delivery
				if delivery != "" {
					delivery += fmt.Sprint(i)
				}
				l.load(sent(i, "Your job ended.", tc.writer, delivery), sent(i, "Go on.", ana, fmt.Sprint("d", i, "@2")), sent(i, "Do it all.", ana, fmt.Sprint("d", i, "@2")))
			}
			both(0)
			newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
` + tc.want + `
  text: Your job ended.
user (message d0) (user ana@example.com)
  text: Go on.
  text: Do it all.`)
			for i := range 9 {
				both(i + 1)
			}
			partsOfSizesGiveTheWhole(t, l, partSize{2, 400}, partSize{3, 900})
		})
	}
}

func TestATurnThatFailedSaysSo(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), said("m1", "Quota exceeded."), turnEnded("t1", "_failed"),
		turnStarted("t2"), said("m2", "Hm."), turnEnded("t2", "cancelled"), turnStarted("t3"), turnEnded("t3", "refusal"))
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
assistant
  text: Quota exceeded.
user (event notice)
  text: The reply failed:
  text: The agent's model gave an error.
assistant
  text: Hm.
user (event notice)
  text: The reply failed:
  text: The model refused to answer.`)
}

func TestAProgramThatHangs(t *testing.T) {
	t.Parallel()
	state := func(name string) string {
		return fmt.Sprintf(`{"sessionUpdate":"_program_state","state":%q,"since":"2026-12-30T05:01:12Z"}`, name)
	}
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), said("m1", "I wait."), state("silent"))
	l.state = slices.Clone(l.lines[2:])
	for i := range 5 {
		l.say(programSession, said("m2", fmt.Sprint(i)))
	}
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	page := newScreen(t).apply(v.replay().Frames)
	if turn := page.state["turn"]; turn["silent"] != true || turn["running"] != true {
		t.Errorf("while the program hangs the turn is %v", turn)
	}
	l.say(programSession, state("answers"))
	v.waitFor("the program answers again", page, func() bool { return page.state["turn"]["silent"] == nil })
	if page.state["turn"]["turnId"] != "t1" {
		t.Errorf("after the hang the turn is %v", page.state["turn"])
	}
	l.say(programSession, state("silent"), turnEnded("t1", "end_turn"))
	v.waitFor("the program hangs again", page, func() bool { return page.state["turn"]["silent"] == true && page.state["turn"]["running"] == false })
}

func TestAStoppedCallIsNotShownAsRunning(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"),
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"bash","title":"sleep 60","status":"pending","rawInput":{"command":"sleep 60"}}`,
		turnEnded("t1", "cancelled"),
	)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
assistant
  bash { "command": "sleep 60" } "sleep 60"
result c1 failed: Stopped before it ended.`)
}

func TestAStopEndsTheCallThatCameBeforeTheStartOfItsTurn(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), person("d1", "Watch the build."),
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"monitor","title":"the build","status":"pending","rawInput":{"job":"build"}}`,
		turnEnded("t1", "end_turn"),
		`{"sessionUpdate":"tool_call","toolCallId":"c2","name":"bash","title":"sleep 60","status":"pending","rawInput":{"command":"sleep 60"}}`,
		turnStarted("t2"),
		turnEnded("t2", "cancelled"),
	)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
user (message d1) (user ana@example.com)
  text: Watch the build.
assistant
  monitor { "job": "build" } "the build"
assistant
  bash { "command": "sleep 60" } "sleep 60"
result c2 failed: Stopped before it ended.`)
}

func TestCodexSendsTheOutputAfterTheEndWhenItLoads(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.load(
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"exec_command","title":"echo hi","status":"completed","content":[{"type":"terminal","terminalId":"c1"}],"rawInput":{"command":"echo hi"}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"c1","_meta":{"terminal_output_delta":{"data":"hi\n","terminal_id":"c1"},"terminal_exit":{"exit_code":0,"signal":null,"terminal_id":"c1"}}}`,
	)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
assistant
  exec_command { "command": "echo hi" } "echo hi"
result c1 ok: hi⏎`)
}

func TestNothingIsBeingWrittenAfterANewStartOfTheProgram(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.load(person("d0", "[Request interrupted by user]"), person("d1", "Hello."), said("m1", "Hi."),
		`{"sessionUpdate":"user_message_chunk","messageId":"c1","content":{"type":"text","text":"[Request interrupted by user for tool use]"}}`)
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	shown := newScreen(t).apply(v.replay().Frames)
	shown.want(`
user (message d0) (user ana@example.com)
  text: [Request interrupted by user]
user (message d1) (user ana@example.com)
  text: Hello.
assistant
  text: Hi.`)
	l.say(programSession, said("m1", " Again."), person("d2", "And now?"), said("m2", "A new reply."))
	v.waitFor("words without a turn", shown, func() bool {
		return strings.Contains(shown.text(), "Hi. Again.") && strings.Contains(shown.text(), "A new reply.")
	})
	if strings.Contains(shown.text(), "streaming") {
		t.Errorf("without a turn the page shows a reply that is being written:\n%s", shown.text())
	}
}

func TestEventsBesideTheTurns(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession,
		`{"sessionUpdate":"compaction_update","compactionId":"k1","status":"in_progress"}`,
		`{"sessionUpdate":"compaction_update","compactionId":"k1","status":"completed","summary":[{"type":"text","text":"We fixed the test."}]}`,
		`{"sessionUpdate":"compaction_update","compactionId":"k1","status":"completed"}`,
		`{"sessionUpdate":"notice","severity":"warning","title":"Low disk.","description":"2 GiB left."}`,
		`{"sessionUpdate":"compaction_update","compactionId":"k2","status":"completed"}`,
	)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
user (event compaction)
  text: Compaction:
  text: We fixed the test.
user (event notice)
  text: Warning:
  text: Low disk.⏎2 GiB left.
user (event compaction)
  text: Compaction:
  text: The earlier conversation was shortened.`)
}

func TestACompactionThatIsStoppedOrWritesItsSummaryInPieces(t *testing.T) {
	t.Parallel()
	update := func(id, status string) string {
		return fmt.Sprintf(`{"sessionUpdate":"compaction_update","compactionId":%q,"status":%q}`, id, status)
	}
	piece := func(id, words string) string {
		return fmt.Sprintf(`{"sessionUpdate":"compaction_summary_chunk","compactionId":%q,"content":{"type":"text","text":%q}}`, id, words)
	}
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), update("k1", "in_progress"), piece("k1", "We fixed "), piece("k1", "the test."), update("k1", "completed"),
		update("k2", "in_progress"), update("k2", "cancelled"), piece("k2", "We "), update("k3", "in_progress"), piece("k3", "We "), update("k3", "cancelled"),
		piece("k4", "They "), piece("k4", "spoke."), update("k5", "completed"), piece("k5", "We fixed it."),
		update("k6", "in_progress"), piece("k6", "All is "), piece("k6", "done."),
		`{"sessionUpdate":"compaction_update","compactionId":"k6","status":"completed","summary":[{"type":"text","text":"All is done."}]}`,
		update("k7", "failed"), piece("k7", "We "),
		`{"sessionUpdate":"compaction_update","compactionId":"k8","status":"completed","summary":[{"type":"text","text":"The earlier conversation was shortened."}]}`,
		piece("k8", " It was long."), turnEnded("t1", "cancelled"))
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
user (event compaction)
  text: Compaction:
  text: We fixed the test.
user (event compaction)
  text: Compaction:
  text: The earlier conversation was not shortened.
user (event compaction)
  text: Compaction:
  text: The earlier conversation was not shortened.
user (event compaction)
  text: Compaction:
  text: They spoke.
user (event compaction)
  text: Compaction:
  text: We fixed it.
user (event compaction)
  text: Compaction:
  text: All is done.
user (event compaction)
  text: Compaction:
  text: The earlier conversation could not be shortened.
user (event compaction)
  text: Compaction:
  text: The earlier conversation was shortened. It was long.`)
}

func TestTheStateBesideTheConversation(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession,
		`{"sessionUpdate":"available_commands_update","availableCommands":[{"name":"compact","description":"Shorten it","input":null},{"name":"two words","description":"no"}]}`,
		`{"sessionUpdate":"config_option_update","configOptions":[{"id":"mode","category":"mode","type":"select","currentValue":"plan","options":[]},{"id":"model","category":"model","type":"select","currentValue":"gpt-x","options":[{"value":"gpt-x","name":"X"},{"group":"g","name":"More","options":[{"value":"gpt-y","name":"Y"}]}]},{"id":"effort","category":"thought_level","type":"select","currentValue":"low","options":[{"value":"low","name":"Low"},{"value":"high","name":"High"}]}]}`,
		`{"sessionUpdate":"plan","entries":[{"content":"Read","priority":"high","status":"completed"},{"content":"Write","priority":"high","status":"in_progress","_meta":{"omp":{"phase":"Work"}}}]}`,
		`{"sessionUpdate":"plan_update","plan":{"type":"markdown","planId":"p","content":"# Plan"}}`,
		`{"sessionUpdate":"usage_update","used":500,"size":1000}`,
		said("m1", "Hi."),
	)
	page := newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames)
	for kind, want := range map[string]string{
		"commands": `{"commands":[{"description":"Shorten it","name":"compact","source":"prompt"}]}`,
		"settings": `{"model":"gpt-x","models":["gpt-x","gpt-y"],"reported":true,"settable":true,"thinking":{"level":"low","levels":["low","high"]}}`,
		"plan":     `{"entries":[{"content":"Read","status":"completed"},{"content":"Write","phase":"Work","status":"in_progress"}]}`,
		"context":  `{"contextWindow":1000,"tokens":500}`,
	} {
		if got, _ := json.Marshal(page.state[kind]); string(got) != want {
			t.Errorf("%s = %s, want %s", kind, got, want)
		}
	}
	for _, row := range page.rows {
		if row.Message.Model != "gpt-x" {
			t.Errorf("the reply names model %q", row.Message.Model)
		}
	}
}

func TestTheDefaultChoiceSaysWhatItRuns(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ model, effort, want string }{
		"described": {
			model:  `{"value":"default","name":"Default (recommended)","description":"Sonnet 5.6"}`,
			effort: `{"value":"default","name":"Default","description":"medium"}`,
			want:   `["default",["default","opus"],{"default":"default (Sonnet 5.6)"},"default",["default","high"],{"default":"default (medium)"}]`,
		},
		"described with more after the name": {
			model:  `{"value":"default","name":"Default (recommended)","description":"Opus 5.6 · For your toughest challenges"}`,
			effort: `{"value":"default","name":"Default"}`,
			want:   `["default",["default","opus"],{"default":"default (Opus 5.6)"},"default",["default","high"],null]`,
		},
		"not described": {
			model:  `{"value":"default","name":"Default","description":null}`,
			effort: `{"value":"default","name":"Default","description":"Default"}`,
			want:   `["default",["default","opus"],null,"default",["default","high"],null]`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l := startLauncher(t)
			l.say(programSession, `{"sessionUpdate":"config_option_update","configOptions":[`+
				`{"id":"mode","category":"mode","type":"select","currentValue":"default","options":[{"value":"default","name":"Default","description":"Standard mode"}]},`+
				`{"id":"model","category":"model","type":"select","currentValue":"default","options":[`+c.model+`,{"value":"opus","name":"Opus 5.6","description":"Opus 5.6 · Most able"}]},`+
				`{"id":"effort","category":"thought_level","type":"select","currentValue":"default","options":[`+c.effort+`,{"value":"high","name":"High"}]}]}`)
			settings := newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).state["settings"]
			thinking, _ := settings["thinking"].(map[string]any)
			got, _ := json.Marshal([]any{settings["model"], settings["models"], settings["modelLabels"], thinking["level"], thinking["levels"], thinking["labels"]})
			if string(got) != c.want {
				t.Errorf("model, models, their labels, level, levels, their labels = %s, want %s", got, c.want)
			}
		})
	}
}

func TestAViewThatDoesNotReadAllLinesStillHasTheState(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, `{"sessionUpdate":"usage_update","used":1,"size":1000}`)
	for i := range 40 {
		l.say(programSession, person(fmt.Sprint("d", i), strings.Repeat("x", 4000)))
	}
	l.partBytes = 20_000
	l.turn = "t9"
	l.state = []json.RawMessage{json.RawMessage(`{"sessionId":"root","update":{"sessionUpdate":"usage_update","used":7,"size":1000},"_meta":{"dev.theorem.legion/line":1,"dev.theorem.legion/at":5}}`)}
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 3
	page := newScreen(t).apply(watch(t, source).replay().Frames)
	if page.state["context"]["tokens"] != 7.0 {
		t.Errorf("context = %v", page.state["context"])
	}
	if page.state["turn"]["turnId"] != "t9" {
		t.Errorf("turn = %v", page.state["turn"])
	}
	if len(page.rows) != 3 {
		t.Errorf("%d rows in a replay of 3", len(page.rows))
	}
}

func TestAReplaySaysHowFarItGoes(t *testing.T) {
	t.Parallel()
	plan := func(step string) string {
		return `{"sessionUpdate":"plan","entries":[{"content":"` + step + `","priority":"high","status":"pending"}]}`
	}
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), plan("Read"), person("d1", "Go on."))
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	first := v.replay()
	page := newScreen(t).apply(first.Frames)
	old := page.seqs["plan"]
	l.say(programSession, plan("Write"))
	v.waitFor("the new plan", page, func() bool { return page.seqs["plan"] > old })
	if first.Seq < old || first.Seq >= page.seqs["plan"] {
		t.Errorf("the replay goes to %d, its plan is %d and the next one %d", first.Seq, old, page.seqs["plan"])
	}
}

func TestSubagents(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"),
		`{"sessionUpdate":"subagent_update","sessionId":"kid","title":"Count","description":"general-purpose","capabilities":{"cancel":{}}}`,
		`{"sessionUpdate":"subagent_update","sessionId":"kid","state":{"state":"running"}}`,
		`{"sessionUpdate":"session_message","messageId":"s1","senderSessionId":"root","recipientSessionId":"kid","content":[{"type":"text","text":"Count to two."}]}`,
	)
	l.say("kid",
		`{"sessionUpdate":"session_message","messageId":"s1","senderSessionId":"root","recipientSessionId":"kid","content":[{"type":"text","text":"Count to two."}]}`,
		`{"sessionUpdate":"tool_call","toolCallId":"k1","name":"Bash","title":"seq 2","status":"pending","rawInput":{"command":"seq 2"}}`,
	)
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	main := newScreen(t).apply(v.replay().Frames)
	main.want("user (event)\n  text: Message to Count:\n  text: Count to two.")
	kids := func() map[string]any { return main.state["subagents"]["subagents"].([]any)[0].(map[string]any) }
	if kid := kids(); kid["title"] != "Count" || kid["agent"] != "general-purpose" || kid["state"] != "running" {
		t.Errorf("subagent = %v", kid)
	}
	cursor, _ := kids()["transcriptCursor"].(string)
	frames, earlier := page(t, source, cursor)
	newScreen(t).apply(frames).want(`
user (event)
  text: Message from the main agent:
  text: Count to two.
assistant
  Bash { "command": "seq 2" } "seq 2"`)
	if earlier != "" {
		t.Errorf("earlier = %q for a whole transcript", earlier)
	}

	l.say("kid", `{"sessionUpdate":"tool_call","toolCallId":"k2","name":"Bash","title":"seq 3","status":"pending","rawInput":{"command":"seq 3"}}`)
	v.waitFor("the list names what the subagent does", main, func() bool { return kids()["activity"] == "seq 3" })
	l.say(programSession, `{"sessionUpdate":"subagent_update","sessionId":"kid","state":{"state":"idle","stopReason":"end_turn"}}`)
	v.waitFor("the subagent has ended", main, func() bool { return kids()["state"] == "completed" && kids()["endedAt"] != nil })
	if kids()["title"] != "Count" {
		t.Errorf("an update with the state alone took the title away: %v", kids())
	}
}

func TestASubagentOfOhMyPiIsTitledByItsTaskAndCountsItsTools(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	task := func(fields string) string {
		return `{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"in_progress","rawOutput":{"content":[{"type":"text","text":"Spawned"}],"details":{"progress":[{"id":"Echo","agent":"task","assignment":"Run the command\n` + "`sleep 8`" + `.",` + fields + `}]}}}`
	}
	l.say(programSession, turnStarted("t1"),
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"task","title":"One subagent","status":"pending","rawInput":{}}`,
		task(`"status":"running","toolCount":0`))
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	page := newScreen(t).apply(v.replay().Frames)
	row := func() string {
		kid := page.state["subagents"]["subagents"].([]any)[0].(map[string]any)
		return fmt.Sprint(kid["title"], " | ", kid["state"], " | ", kid["toolCount"], " | ", kid["toolCallId"], " | ", kid["activity"])
	}
	shows := func(name, want string) {
		t.Helper()
		v.waitFor(name+": "+want, page, func() bool { return row() == want })
	}
	shows("the words of the task are the title", "Run the command `sleep 8`. | running | 0 | c1 | <nil>")
	l.say(programSession, task(`"status":"running","toolCount":1,"currentTool":"bash","currentToolArgs":"sleep 8\necho done"`))
	shows("the tool that runs", "Run the command `sleep 8`. | running | 1 | c1 | bash: sleep 8")
	l.say(programSession, task(`"status":"running","toolCount":1,"description":"Sleep for 8 s"`))
	shows("the label of the task, and no tool between two", "Sleep for 8 s | running | 1 | c1 | <nil>")
	l.say(programSession,
		task(`"status":"running","toolCount":2,"currentTool":"bash","currentToolIntent":"Waiting"`),
		`{"sessionUpdate":"tool_call","toolCallId":"c2","name":"wait","title":"Wait","status":"pending","rawInput":{}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"completed","rawOutput":{"content":[{"type":"text","text":"done"}],"details":{"jobs":[{"id":"Echo","type":"task","status":"completed"}]}}}`)
	shows("another tool's word of the end", "Sleep for 8 s | completed | 2 | c1 | <nil>")
}

// The page refuses a list of subagents in which one text is longer than its limit.
func TestTheRowOfASubagentKeepsToTheLimitOfThePage(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	long := strings.Repeat("x", 2*contracts.AgentStreamWorkTextChars)
	l.say(programSession, turnStarted("t1"),
		`{"sessionUpdate":"tool_call","toolCallId":"`+long+`","name":"task","title":"One subagent","status":"pending","rawInput":{}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"`+long+`","status":"in_progress","rawOutput":{"content":[{"type":"text","text":"Spawned"}],"details":{"progress":[{"id":"Echo","agent":"task","assignment":"`+long+`","status":"running","toolCount":1,"currentTool":"`+long+`"}]}}}`)
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	kid := newScreen(t).apply(v.replay().Frames).state["subagents"]["subagents"].([]any)[0].(map[string]any)
	for _, field := range []string{"title", "toolCallId", "activity"} {
		if text, _ := kid[field].(string); text == "" || len(text) > contracts.AgentStreamWorkTextChars+len(contracts.AgentStreamTruncationSuffix) {
			t.Errorf("the %s of the subagent has %d characters, want 1 to %d and the mark of a cut", field, len(text), contracts.AgentStreamWorkTextChars)
		}
	}
}

func TestASubagentWithItsOwnLinesKeepsTheToolsThatItsTaskCallCounts(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	task := func(fields string) string {
		return `{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"in_progress","rawOutput":{"content":[{"type":"text","text":"Spawned"}],"details":{"progress":[{"id":"Echo","agent":"task","assignment":"Echo it",` + fields + `}]}}}`
	}
	l.say(programSession, turnStarted("t1"),
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"task","title":"One subagent","status":"pending","rawInput":{}}`,
		task(`"status":"pending","toolCount":0`),
		`{"sessionUpdate":"subagent_update","sessionId":"Echo","title":"Say a word","description":"task","state":{"state":"running"}}`)
	l.say("Echo",
		`{"sessionUpdate":"session_message","messageId":"s1","senderSessionId":"root","recipientSessionId":"Echo","content":[{"type":"text","text":"Echo it"}]}`,
		`{"sessionUpdate":"tool_call","toolCallId":"k1","name":"bash","title":"echo it","status":"pending","rawInput":{"command":"echo it"}}`)
	l.say(programSession, task(`"status":"pending","toolCount":1,"currentTool":"bash","currentToolArgs":"echo it"`))
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	main := newScreen(t).apply(v.replay().Frames)
	kids := func() []any { return main.state["subagents"]["subagents"].([]any) }
	row := func() string {
		kid := kids()[0].(map[string]any)
		return fmt.Sprint(len(kids()), " | ", kid["title"], " | ", kid["state"], " | ", kid["toolCount"], " | ", kid["toolCallId"], " | ", kid["activity"])
	}
	if got, want := row(), "1 | Say a word | running | 1 | c1 | bash: echo it"; got != want {
		t.Errorf("subagents = %s, want %s", got, want)
	}
	cursor, _ := kids()[0].(map[string]any)["transcriptCursor"].(string)
	frames, _ := page(t, source, cursor)
	newScreen(t).apply(frames).want(`
user (event)
  text: Message from the main agent:
  text: Echo it
assistant
  bash { "command": "echo it" } "echo it"`)
	l.say(programSession,
		`{"sessionUpdate":"subagent_update","sessionId":"Echo","state":{"state":"idle","stopReason":"end_turn"}}`,
		task(`"status":"running","toolCount":2,"currentTool":"bash"`))
	want := "1 | Say a word | completed | 2 | c1 | <nil>"
	v.waitFor(want, main, func() bool { return row() == want })

	l.say(programSession, `{"sessionUpdate":"subagent_update","sessionId":"Echo","state":{"state":"running"},"_meta":{"omp":{"toolCallId":"c1","toolCount":0}}}`)
	l.say("Echo", `{"sessionUpdate":"tool_call","toolCallId":"k2","name":"bash","title":"echo it again","status":"pending","rawInput":{"command":"echo it again"}}`)
	again := "1 | Say a word | running | 0 | c1 | echo it again"
	v.waitFor(again, main, func() bool { return row() == again })

	l.say(programSession, `{"sessionUpdate":"subagent_update","sessionId":"Echo.Deep","title":"Say it again","description":"task","state":{"state":"running"},"_meta":{"omp":{"toolCallId":"k2","toolCount":3}}}`)
	l.say("Echo.Deep", `{"sessionUpdate":"tool_call","toolCallId":"d1","name":"read","title":"notes.md","status":"pending","rawInput":{"path":"notes.md"}}`)
	v.waitFor("the subagent of the subagent", main, func() bool {
		if len(kids()) != 2 {
			return false
		}
		kid := kids()[1].(map[string]any)
		return fmt.Sprint(kid["title"], " | ", kid["toolCount"], " | ", kid["toolCallId"], " | ", kid["activity"]) == "Say it again | 3 | k2 | notes.md"
	})
}

func TestSubagentsOfOhMyPiComeFromTheToolsResult(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	task := func(status string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"in_progress","rawOutput":{"content":[{"type":"text","text":"Spawned"}],"details":{"progress":[{"id":"Echo","agent":"task","status":%q,"task":"Echo it"}]}}}`, status)
	}
	l.say(programSession,
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"task","title":"One subagent","status":"pending","rawInput":{}}`, task("pending"), task("running"))
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	page := newScreen(t).apply(v.replay().Frames)
	kid := func() map[string]any { return page.state["subagents"]["subagents"].([]any)[0].(map[string]any) }
	if got := kid(); got["title"] != "Echo" || got["agent"] != "task" || got["state"] != "running" || got["transcriptCursor"] != nil {
		t.Errorf("subagent = %v", got)
	}
	l.say(programSession,
		`{"sessionUpdate":"tool_call","toolCallId":"c2","name":"wait","title":"Wait","status":"pending","rawInput":{}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"completed","rawOutput":{"content":[{"type":"text","text":"done"}],"details":{"jobs":[{"id":"Echo","type":"task","status":"completed"},{"id":"bg_1","type":"bash","status":"running"}]}}}`)
	v.waitFor("the wait's result ends the subagent", page, func() bool { return kid()["state"] == "completed" })
	if all := page.state["subagents"]["subagents"].([]any); len(all) != 1 {
		t.Errorf("a background command is listed as a subagent: %v", all)
	}
}

func TestTheEndOfBackgroundWorkIsAnEventAndEndsItsSubagent(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	// Oh My Pi's own line names no writer.
	told := func(id, words string) string { return text("user_message_chunk", id, words) }
	l.say(programSession,
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"task","title":"Subagents","status":"pending","rawInput":{}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed","rawOutput":{"content":[{"type":"text","text":"Spawned"}],"details":{"progress":[{"id":"Echo","agent":"task","status":"running"},{"id":"Lint","agent":"task","status":"pending"},{"id":"Read","agent":"task","status":"running"}]}}}`,
	)
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	page := newScreen(t).apply(v.replay().Frames)
	states := func() string {
		var shown []string
		for _, kid := range page.state["subagents"]["subagents"].([]any) {
			row := kid.(map[string]any)
			shown = append(shown, fmt.Sprint(row["id"], " ", row["state"], " ", row["endedAt"] != nil))
		}
		return strings.Join(shown, ", ")
	}
	l.say(programSession,
		`{"sessionUpdate":"tool_call","toolCallId":"c2","name":"bash","title":"Sleep","status":"pending","rawInput":{}}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"completed","rawOutput":{"content":[{"type":"text","text":"[backgrounded as sleep-1]"}],"details":{"async":{"state":"running","jobId":"sleep-1","type":"bash"}}}}`,
		told("n1", "Background job Echo finished after 33.5s: Echo\nBackground job sleep-1 failed (exit code 2) after 1m2s: sleep 62; false"),
		person("d1", "Background job Read finished after 1.0s: Read"),
		told("n2", "Background job Read finished after 1.0s: Read\nSo says the note."),
		told("n3", "Background job Lint-2 was cancelled: Lint"),
		// The rest of a note stays on its event; a person's message under the same ID is a message of its own.
		told("n4", "Background job Nap finished after 2.0s: nap"),
		told("n4", "More."),
		person("n4", "Go on."),
		told("n5", "Background job build-1 finished after 3d2h: make"),
		said("m1", "Done."),
	)
	v.waitFor("the reply after the lines", page, func() bool { return strings.Contains(page.text(), "Done.") })
	if got, want := states(), "Echo completed true, Lint incomplete true, Read running false"; got != want {
		t.Errorf("subagents = %s, want %s", got, want)
	}
	for _, want := range []string{
		`user (event)
  text: Oh My Pi background result:
  text: Background job Echo finished after 33.5s: Echo⏎Background job sleep-1 failed (exit code 2) after 1m2s: sleep 62; false
  job task Echo completed 33500ms
  job bash sleep-1 failed 62000ms`,
		`user (message d1) (user ana@example.com)
  text: Background job Read finished after 1.0s: Read`,
		`user (system Unknown writer)
  text: Background job Read finished after 1.0s: Read⏎So says the note.`,
		`user (event)
  text: Oh My Pi background result:
  text: Background job Lint-2 was cancelled: Lint
  job task Lint-2 cancelled 0ms`,
		`user (event)
  text: Oh My Pi background result:
  text: Background job build-1 finished after 3d2h: make
  job ? build-1 completed 266400000ms`,
	} {
		if !strings.Contains(page.text(), want) {
			t.Errorf("the page does not show\n%s\nbut\n%s", want, page.text())
		}
	}
	if strings.Contains(page.text(), "Unknown writer)\n  text: More.") || !strings.Contains(page.text(), "More.") {
		t.Errorf("the rest of a job's note is not on its event:\n%s", page.text())
	}
	if want := "user (message n4) (user ana@example.com)\n  text: Go on."; !strings.Contains(page.text(), want) || strings.Count(page.text(), "Go on.") != 1 {
		t.Errorf("the person's message is not a row of its own:\n%s", page.text())
	}
	for id := range page.rows {
		if strings.HasPrefix(id, "e:") && !strings.HasPrefix(id, "e:omp:") {
			t.Errorf("the event %s is not one that the page reads the jobs of", id)
		}
	}
}

func TestWhatABackgroundJobReturnedStandsInTheRowOfItsEnd(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	runs := func(call, job string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed","rawOutput":{"content":[{"type":"text","text":"[backgrounded as %s]"}],"details":{"async":{"state":"running","jobId":%q,"type":"bash"}}}}`, call, job, job)
	}
	returned := func(call, status, output, details string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":%q,"rawOutput":{"content":[{"type":"text","text":%q}],"details":{%s}},"content":[{"type":"content","content":{"type":"text","text":"$ the command"}},{"type":"content","content":{"type":"text","text":%q}}]}`,
			call, status, output, details, output)
	}
	l.say(programSession,
		turnStarted("t1"), person("d1", "Start them."),
		asked("sum"), runs("sum", "sum-1"), asked("lint"), runs("lint", "lint-1"), asked("serve"), runs("serve", "serve-1"),
		said("m1", "They run."), turnEnded("t1", "end_turn"),
		returned("sum", "completed", "1646\n\n[took 25.03s]", `"wallTimeMs":25033.6,"async":{"state":"completed","jobId":"sum-1","type":"bash"}`),
		turnStarted("t2"),
		text("user_message_chunk", "n1", "Background job sum-1 finished after 25.0s: Sum"),
		said("m2", "It is 1646."),
	)
	partsGiveTheWhole(t, l, 300)
	l.say(programSession,
		returned("lint", "failed", "no such file", `"exitCode":2,"async":{"state":"failed","jobId":"lint-1","type":"bash"}`),
		turnEnded("t2", "end_turn"), turnStarted("t3"),
		text("user_message_chunk", "n2", "Background job lint-1 failed (exit code 2) after 3.0s: Lint\nBackground job serve-1 was cancelled: Serve"),
		asked("look"),
		returned("look", "completed", "Spawned Alpha and Beta.", `"async":{"state":"running","jobId":"Alpha","type":"task"}`),
		said("m3", "Lint failed."), turnEnded("t3", "end_turn"),
		returned("look", "completed", "Background task Beta failed.", `"wallTimeMs":40000,"async":{"state":"completed","jobId":"Alpha","type":"task"}`),
		turnStarted("t4"),
		text("user_message_chunk", "n3", "Background job Alpha finished after 30.0s: Alpha\nBackground job Beta failed after 40.0s: Beta"),
		said("m4", "Alpha has it."), turnEnded("t4", "end_turn"),
	)
	page := newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames)
	for _, want := range []string{
		`user (event)
  text: Oh My Pi background result:
  text: Background job sum-1 finished after 25.0s: Sum⏎1646⏎⏎[took 25.03s]
  job bash sum-1 completed 25034ms`,
		`user (event)
  text: Oh My Pi background result:
  text: Background job lint-1 failed (exit code 2) after 3.0s: Lint⏎no such file⏎Background job serve-1 was cancelled: Serve
  job bash lint-1 failed 3000ms
  job bash serve-1 cancelled 0ms`,
		`user (event)
  text: Oh My Pi background result:
  text: Background job Alpha finished after 30.0s: Alpha⏎Background job Beta failed after 40.0s: Beta
  job task Alpha completed 30000ms`,
	} {
		if !strings.Contains(page.text(), want) {
			t.Errorf("the page does not show\n%s\nbut\n%s", want, page.text())
		}
	}
}

func TestTheEndOfAClaudeCodeTaskIsANoticeAndItsCallShowsTheOutput(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	updated := func(call, meta string) string {
		return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"_meta":{%s}}`, call, meta)
	}
	l.say(programSession,
		turnStarted("t1"), person("d1", "Start it."), asked("toolu_1"),
		`{"sessionUpdate":"tool_call_update","toolCallId":"toolu_1","status":"completed","rawOutput":"Command running in background with ID: b1","_meta":{"terminal_output_delta":{"data":"Command running in background with ID: b1","terminal_id":"toolu_1"}}}`,
		said("m1", "It runs."), turnEnded("t1", "end_turn"),
		updated("toolu_1", `"dev.theorem.legion/taskEnded":"Background command \"Add\" completed (exit code 0)"`),
		updated("toolu_1", `"terminal_output":{"data":"1523\n","terminal_id":"toolu_1"}`),
		updated("toolu_1", `"terminal_exit":{"exit_code":null,"signal":null,"terminal_id":"toolu_1"}`),
		turnStarted("t2"), said("m2", "It is 1523."), turnEnded("t2", "end_turn"),
	)
	partsGiveTheWhole(t, l, 300)
	page := newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames)
	for _, want := range []string{
		`user (event notice)
  text: Claude Code task notification:
  text: Background command "Add" completed (exit code 0)
assistant
  text: It is 1523.
`,
		"result toolu_1 ok: 1523⏎\n",
	} {
		if !strings.Contains(page.text(), want) {
			t.Errorf("the page does not show\n%s\nbut\n%s", want, page.text())
		}
	}
	if strings.Contains(page.text(), "is not shown") {
		t.Errorf("the page says that the start of the output is not shown:\n%s", page.text())
	}
}

func TestPictures(t *testing.T) {
	t.Parallel()
	picture := strings.Repeat("picture!", 70_000)
	data := base64.StdEncoding.EncodeToString([]byte(picture))
	l := startLauncher(t)
	l.say(programSession,
		person("d1", "Look:"),
		fmt.Sprintf(`{"sessionUpdate":"user_message_chunk","messageId":"d1","content":{"type":"image","mimeType":"image/png","data":%q},"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"}}`, data),
		said("m1", "I see it."),
	)
	source := newSource(t, l, agentstream.NewMemory())
	shown := newScreen(t).apply(watch(t, source).replay().Frames)
	shown.want("user (message d1) (user ana@example.com)\n  text: Look:\n  picture image/png 560000\nassistant\n  text: I see it.")
	var cursor string
	for _, row := range shown.rows {
		for _, image := range row.Message.Images {
			cursor = image.Cursor
		}
	}
	var got strings.Builder
	for pieces := 0; cursor != ""; pieces++ {
		if pieces > 5 {
			t.Fatal("the picture does not end")
		}
		frame, err := source.History(t.Context(), dispatchSession, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if !agentstream.ValidHistoryPage(frame, dispatchSession) || len(frame) > 512<<10 {
			t.Fatalf("a piece of %d bytes that Dispatch or the page refuses", len(frame))
		}
		var piece struct {
			Image struct {
				Data string `json:"data"`
				Next string `json:"next"`
			} `json:"image"`
		}
		if err := json.Unmarshal(frame, &piece); err != nil {
			t.Fatal(err)
		}
		got.WriteString(piece.Image.Data)
		cursor = piece.Image.Next
	}
	if got.String() != data {
		t.Errorf("the pieces give %d characters of a picture of %d", got.Len(), len(data))
	}
}

func printed(call, text string) string {
	return fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"_meta":{"terminal_output_delta":{"data":%q,"terminal_id":%q}}}`, call, text, call)
}

func longConversation(turns int) []string {
	var lines []string
	for i := range turns {
		turn := fmt.Sprint("t", i)
		lines = append(lines, turnStarted(turn), person(fmt.Sprint("d", i), fmt.Sprintf("Question %d", i)))
		for step := range 1 + i%4 {
			message, call := fmt.Sprintf("m%d-%d", i, step), fmt.Sprintf("c%d-%d", i, step)
			lines = append(lines, thought(message, "Think "), thought(message, fmt.Sprint(i)), said(message, "Step "))
			if i%3 == 0 {
				lines = append(lines, person(fmt.Sprintf("s%d-%d", i, step), "Also this."))
			}
			lines = append(lines, said(message, fmt.Sprint(step)),
				fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":%q,"name":"Bash","rawInput":{},"status":"pending","title":"Terminal"}`, call),
				fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"rawInput":{"command":"run %d"},"title":"run"}`, call, step))
			switch i % 5 {
			case 1:
				lines = append(lines, printed(call, "first, "), person(fmt.Sprintf("p%d-%d", i, step), "Is it done?"), printed(call, "second, "),
					printed(call, "third"),
					fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed","_meta":{"terminal_exit":{"exit_code":0}}}`, call))
			case 2:
				lines = append(lines, fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed","rawInput":{"command":"run %d","found":%d},"rawOutput":"ok"}`, call, step, i))
			default:
				lines = append(lines, fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed","rawOutput":"out %d"}`, call, step))
			}
		}
		if i%7 == 0 {
			lines = append(lines, fmt.Sprintf(`{"sessionUpdate":"compaction_update","compactionId":"k%d","status":"in_progress"}`, i),
				fmt.Sprintf(`{"sessionUpdate":"compaction_update","compactionId":"k%d","status":"completed"}`, i))
		}
		if i%6 == 5 {
			lines = append(lines, fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":"o%d","name":"Bash","rawInput":{"command":"wait"},"status":"pending"}`, i),
				person(fmt.Sprint("w", i), "Wait."), said(fmt.Sprint("w", i), "I wait."), person(fmt.Sprint("x", i), "Stop."), turnEnded(turn, "cancelled"),
				fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":"e%d","name":"Bash","rawInput":{"command":"early"},"status":"pending"}`, i),
				turnStarted(fmt.Sprint("own", i)), said(fmt.Sprint("own", i), "By myself."), turnEnded(fmt.Sprint("own", i), "cancelled"))
			continue
		}
		lines = append(lines, said(fmt.Sprint("z", i), "Answer "), said(fmt.Sprint("z", i), fmt.Sprint(i)), turnEnded(turn, "end_turn"))
	}
	return lines
}

func TestPartsOfAConversationGiveTheWholeOne(t *testing.T) {
	t.Parallel()
	t.Run("as it happened", func(t *testing.T) {
		l := startLauncher(t)
		l.say(programSession, longConversation(6)...)
		partsOfSizesGiveTheWhole(t, l, partSize{1, 1}, partSize{7, 900}, partSize{40, 3000})
	})
	t.Run("loaded, when the launcher knows the time of some messages", func(t *testing.T) {
		l := startLauncher(t)
		for i, update := range saved(longConversation(6)) {
			at := int64(0)
			if strings.Contains(update, "person:") {
				at = logStart - 1_000_000 + int64(i)
			}
			l.loadAt(at, update)
		}
		partsOfSizesGiveTheWhole(t, l, partSize{2, 700}, partSize{7, 1 << 20})
	})
	t.Run("loaded, when each line has its time", func(t *testing.T) {
		l := startLauncher(t)
		l.loadTimed(saved(longConversation(6))...)
		partsOfSizesGiveTheWhole(t, l, partSize{2, 700}, partSize{7, 1 << 20})
	})
}

type partSize struct{ rows, bytes int }

func partsGiveTheWhole(t *testing.T, l *launcher, least int) {
	t.Helper()
	sizes := []partSize{{1, 1}, {2, 700}, {7, 900}, {40, 3000}, {7, 1 << 20}}
	for i := range sizes {
		sizes[i].bytes = max(sizes[i].bytes, least)
	}
	partsOfSizesGiveTheWhole(t, l, sizes...)
}

func partsOfSizesGiveTheWhole(t *testing.T, l *launcher, sizes ...partSize) {
	t.Helper()
	all := newSource(t, l, agentstream.NewMemory())
	all.rows = 10_000
	whole := watch(t, all).replay()
	if whole.Earlier != nil {
		t.Fatalf("the conversation does not fit one replay: earlier = %q", *whole.Earlier)
	}
	want := newScreen(t).apply(whole.Frames).text()
	for _, size := range sizes {
		t.Run(fmt.Sprintf("%d rows from parts of %d bytes", size.rows, size.bytes), func(t *testing.T) {
			l.mu.Lock()
			l.partBytes = size.bytes
			l.mu.Unlock()
			source := newSource(t, l, agentstream.NewMemory())
			source.rows = size.rows
			replay := watch(t, source).replay()
			got := newScreen(t).apply(replay.Frames)
			seen := map[string]int64{}
			once := func(frames []json.RawMessage) {
				here := map[string]int64{}
				for _, raw := range frames {
					var frame shownFrame
					if err := json.Unmarshal(raw, &frame); err != nil {
						t.Fatal(err)
					}
					id := frame.Message.ID + frame.Result.ID
					if id == "" {
						continue
					}
					newer, twice := seen[id]
					older, again := here[id]
					if (twice || again) && frame.Kind == "message" || twice && newer <= frame.Seq || again && older >= frame.Seq {
						t.Errorf("%s comes twice", id)
					}
					here[id] = frame.Seq
				}
				for id, seq := range here {
					seen[id] = seq
				}
			}
			once(replay.Frames)
			pages := 1
			for cursor := replay.Earlier; cursor != nil && *cursor != ""; pages++ {
				frames, earlier := page(t, source, *cursor)
				if len(frames) == 0 {
					t.Fatalf("page %d is empty", pages)
				}
				once(frames)
				got.apply(frames)
				cursor = &earlier
			}
			got.want(want)
			if len(got.rows)+len(got.results) > size.rows && pages < 2 {
				t.Errorf("only %d page, so this run cut nothing", pages)
			}
		})
	}
}

func TestALoadedCallStandsBeforeTheMessageThatCameWhileItRan(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	var want strings.Builder
	for i := range 8 {
		began := l.start - 1_000_000 + int64(i)*100
		l.loadAt(began, person(fmt.Sprint("d", i), "Run it."))
		l.loadAt(began+20, person(fmt.Sprint("s", i), "Say also why."))
		l.loadAt(began+30, thought(fmt.Sprint("r", i), "I wait."))
		l.loadAt(began+10, fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":"c%d","name":"Bash","status":"completed","title":"wait","rawInput":{"command":"wait"}}`, i))
		l.loadAt(began+40, fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":"c%d","_meta":{"terminal_output_delta":{"data":"ready"},"terminal_exit":{"exit_code":0}}}`, i))
		l.loadAt(began+50, said(fmt.Sprint("m", i), "Done."))
		fmt.Fprintf(&want, `user (message d%d) (user ana@example.com)
  text: Run it.
assistant
  Bash { "command": "wait" } "wait"
user (message s%d) (user ana@example.com)
  text: Say also why.
assistant
  reasoning: I wait.
assistant
  text: Done.
`, i, i)
	}
	for i := range 8 {
		fmt.Fprintf(&want, "result c%d ok: ready\n", i)
	}
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(want.String())
	partsOfSizesGiveTheWhole(t, l, partSize{2, 400}, partSize{3, 900}, partSize{7, 3000})
}

func TestACommandThatNeverStopsPrinting(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.partBytes = 100_000
	l.say(programSession, turnStarted("t1"), person("d1", "Start the server."),
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"Bash","rawInput":{},"status":"pending","title":"Terminal"}`)
	for range 100 {
		l.say(programSession, printed("c1", strings.Repeat("x", 6_500)))
	}
	l.say(programSession, turnEnded("t1", "end_turn"), turnStarted("t2"), person("d2", "Next"), said("m2", "Answer"), turnEnded("t2", "end_turn"),
		printed("c1", "still here"))
	source := newSource(t, l, agentstream.NewMemory())
	source.longRead = 400_000
	replay := watch(t, source).replay()
	newScreen(t).apply(replay.Frames).want(`
user (message d2) (user ana@example.com)
  text: Next
assistant
  text: Answer`)
	if l.reads > 5 {
		t.Errorf("one page took %d parts of a log of 7", l.reads)
	}
}

func TestAMessageThatTheAgentRefused(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	refused := `{"sessionUpdate":"_message_state","messageId":"d1","state":"refused","reason":"%s","prompt":[{"type":"text","text":"/plan do this"}],"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"}}`
	l.say(programSession,
		`{"sessionUpdate":"_message_state","messageId":"d0","state":"saved"}`,
		fmt.Sprintf(refused, "plan_mode"),
		turnEnded("t1", "end_turn"),
		fmt.Sprintf(refused, "plan_mode"),
		strings.Replace(fmt.Sprintf(refused, "odd"), `"d1"`, `"d2"`, 1),
		strings.Replace(fmt.Sprintf(refused, "program_died"), `"d1"`, `"d3"`, 1),
	)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
user (message d1) (user ana@example.com) (refused This agent has no plan mode.)
  text: /plan do this
user (message d2) (user ana@example.com) (refused odd)
  text: /plan do this
user (message d3) (user ana@example.com) (refused The agent's program ended three times while it had this message. The conversation does not have it.)
  text: /plan do this`)
}

func TestAMessageThatAStopLeftUnread(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	state := func(id, name string) string {
		return fmt.Sprintf(`{"sessionUpdate":"_message_state","messageId":%q,"state":%q}`, id, name)
	}
	l.say(programSession, turnStarted("t1"), person("d1", "First."), person("d2", "Second."), said("m1", "Hm."),
		turnEnded("t1", "cancelled"), state("d1", "waiting"), state("d2", "dropped"), state("d9", "waiting"))
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	page := newScreen(t).apply(v.replay().Frames)
	page.want(`
user (message d1) (user ana@example.com) (waiting)
  text: First.
user (message d2) (user ana@example.com) (dropped)
  text: Second.
assistant
  text: Hm.`)

	l.say(programSession, turnStarted("t2"), state("d1", "saved"), person("d2", "Second."), state("d2", "saved"))
	want := `
user (message d1) (user ana@example.com)
  text: First.
user (message d2) (user ana@example.com) (dropped)
  text: Second.
assistant
  text: Hm.
user (message d2) (user ana@example.com)
  text: Second.`
	v.waitFor("the messages went in", page, func() bool { return strings.TrimSpace(page.text()) == strings.TrimSpace(want) })
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(want)
}

func TestACommandOfAPerson(t *testing.T) {
	t.Parallel()
	started := `{"sessionUpdate":"_shell_started","messageId":"d2","command":"git status","_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"}}`
	ended := `{"sessionUpdate":"_shell_ended","messageId":"d2","command":"git status","output":"clean\n","exitCode":1,"ended":"exit","_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"}}`
	report := "!git status⏎⏎```⏎clean⏎```⏎⏎The command ended with exit status 1."
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), said("m1", "One "), started)
	v := watch(t, newSource(t, l, agentstream.NewMemory()))
	page := newScreen(t).apply(v.replay().Frames)
	page.want(`
assistant
  text: One 
user (message d2) (user ana@example.com)
  text: !git status`)
	l.say(programSession, said("m1", "two."), said("m2", "And more."), ended, turnEnded("t1", "end_turn"))
	want := `
assistant
  text: One two.
assistant
  text: And more.
user (message d2) (user ana@example.com)
  text: ` + report
	v.waitFor("the command and the turn ended", page, func() bool {
		return strings.Contains(page.text(), "exit status 1") && !strings.Contains(page.text(), "(streaming)")
	})
	page.want(want)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(want)

	restarted := startLauncher(t)
	restarted.say(programSession, `{"sessionUpdate":"_shell_ended","messageId":"d2","command":"git status","ended":"unknown"}`)
	newScreen(t).apply(watch(t, newSource(t, restarted, agentstream.NewMemory())).replay().Frames).want(`
user (message d2) (system Unknown writer)
  text: !git status⏎⏎The command printed nothing.⏎⏎The command was stopped.`)
}

func TestACommandThatEndsInALaterTurnHasItsOutputOnEveryPage(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	command := func(kind, id, more string) string {
		return fmt.Sprintf(`{"sessionUpdate":"_shell_%s","messageId":%q,"command":"make %s"%s,"_meta":{"dev.theorem.legion/actingFor":"person:ana@example.com"}}`, kind, id, id, more)
	}
	for i := range 6 {
		turn, id := fmt.Sprint("t", i), fmt.Sprint("d", i)
		l.say(programSession, turnStarted(turn), person("p"+turn, "Go on."), command("started", id, ""), said("m"+turn, "On it."), turnEnded(turn, "end_turn"),
			turnStarted(turn+"b"), said("n"+turn, "Still on it."), command("ended", id, `,"output":"built","exitCode":0,"ended":"exit"`), said("o"+turn, "Done."), turnEnded(turn+"b", "end_turn"))
	}
	partsGiveTheWhole(t, l, 300)
}

func TestCorrectedWordsBelongToTheirMessage(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	corrected := "d1@2026-12-30T05:01:12.123456Z"
	l.say(programSession, turnStarted("t1"), person("d1", "Stop at tne."), person(corrected, "Stop at ten."), turnEnded("t1", "cancelled"),
		fmt.Sprintf(`{"sessionUpdate":"_message_state","messageId":%q,"state":"dropped"}`, corrected))
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
user (message d1) (user ana@example.com)
  text: Stop at tne.
user (message d1) (user ana@example.com) (dropped)
  text: Stop at ten.`)
}

func TestAnEarlierPageShowsAStateThatCameAfterItsTurn(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	state := func(id, name string) string {
		return fmt.Sprintf(`{"sessionUpdate":"_message_state","messageId":%q,"state":%q}`, id, name)
	}
	l.say(programSession, turnStarted("t0"), person("d0", "Before."), turnEnded("t0", "end_turn"),
		turnStarted("t1"), person("d1", "First."), person("d2", "Second."), person("d3", "Third."), turnEnded("t1", "cancelled"),
		turnStarted("t2"), said("m1", "Now "), state("d1", "dropped"), state("d2", "dropped"), state("d3", "waiting"), said("m1", "more."),
		person("d1", "First."), state("d1", "saved"), state("d3", "saved"), turnEnded("t2", "end_turn"))
	for i := range 10 {
		turn := fmt.Sprint("b", i)
		l.say(programSession, turnStarted(turn), person("d"+turn, "And this."), turnEnded(turn, "end_turn"))
	}
	partsGiveTheWhole(t, l, 300)
}

func TestAToolResultInTheFormForAClientThatCanRewind(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession,
		`{"sessionUpdate":"tool_call","toolCallId":"c1","name":"Bash","title":"ls","status":"pending","rawInput":{"command":"ls"},"content":[{"type":"content","content":{"type":"text","text":"List the files"}}]}`,
		"{\"sessionUpdate\":\"tool_call_update\",\"toolCallId\":\"c1\",\"status\":\"completed\",\"content\":[{\"type\":\"content\",\"content\":{\"type\":\"text\",\"text\":\"```console\\na\\nb\\n```\"}}]}",
		`{"sessionUpdate":"tool_call","toolCallId":"c2","name":"Bash","title":"true","status":"pending","rawInput":{"command":"true"},"content":[{"type":"content","content":{"type":"text","text":"Do nothing"}}]}`,
		`{"sessionUpdate":"tool_call_update","toolCallId":"c2","status":"completed"}`,
		turnEnded("t1", "end_turn"),
	)
	newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).want(`
assistant
  Bash { "command": "ls" } "ls"
assistant
  Bash { "command": "true" } "true"
result c1 ok: a⏎b
result c2 ok:`)
}

func TestAPageStaysWithinDispatchsLimits(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	for i := range 20 {
		l.say(programSession, person(fmt.Sprint("d", i), strings.Repeat("\u0001<é", 5000)), said(fmt.Sprint("m", i), strings.Repeat("y", 40_000)))
	}
	source := newSource(t, l, agentstream.NewMemory())
	replay := watch(t, source).replay()
	size := 0
	for _, frame := range replay.Frames {
		size += len(frame) + 1
	}
	if size > 512<<10 {
		t.Errorf("a replay with %d bytes of rows", size)
	}
	if replay.Earlier == nil {
		t.Fatal("the replay does not say that there is more")
	}
	if frames, _ := page(t, source, *replay.Earlier); len(frames) == 0 {
		t.Error("the earlier page is empty")
	}
}

func TestANewStartOfTheProgramIsANewConversation(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, claudeTurn...)
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	before := v.replay()
	_, err := source.History(t.Context(), dispatchSession, "probe")
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	oldCursor := place{log: "log-1", line: 5, picture: noPicture}.cursor()

	v.losesItsAgent(l)
	l.mu.Lock()
	l.log, l.start, l.lines = "log-2", logStart+60_000, nil
	l.mu.Unlock()
	l.load(said("m1", "Loaded."))
	v.stop()
	after := watch(t, source).replay()
	if before.Conversation.ID != "log:log-1" || after.Conversation.ID != "log:log-2" {
		t.Errorf("the conversations are %q and %q, want a name for each start that says that earlier rows can be missing", before.Conversation.ID, after.Conversation.ID)
	}
	if after.Conversation.Seq <= before.Conversation.Seq {
		t.Errorf("the new conversation has sequence %d after %d", after.Conversation.Seq, before.Conversation.Seq)
	}
	newScreen(t).apply(before.Frames).apply(after.Frames)
	if _, err := source.History(t.Context(), dispatchSession, oldCursor); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("a place in the old lines answered %v, want %v", err, agentstream.ErrNoResponder)
	}
}

func TestANewStartLeavesNothingOfTheOldOneBesideTheConversation(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), person("d1", "Go"),
		`{"sessionUpdate":"plan","entries":[{"content":"Old step","priority":"high","status":"in_progress"}]}`,
		`{"sessionUpdate":"subagent_update","sessionId":"kid","title":"Old kid","state":{"state":"running"}}`,
		`{"sessionUpdate":"usage_update","used":500,"size":1000}`)
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	page := newScreen(t).apply(v.replay().Frames)
	beside := func(kind string) string {
		shown, _ := json.Marshal(page.state[kind])
		return string(shown)
	}
	for kind, want := range map[string]string{"turn": `"running":true`, "plan": "Old step", "subagents": "Old kid", "context": `"tokens":500`} {
		if got := beside(kind); !strings.Contains(got, want) {
			t.Fatalf("%s = %s before the new start, want %s in it", kind, got, want)
		}
	}
	v.losesItsAgent(l)
	v.stop()
	l.mu.Lock()
	l.log, l.start, l.lines = "log-2", logStart+60_000, nil
	l.mu.Unlock()
	page.apply(watch(t, source).replay().Frames)
	for kind, want := range map[string]string{
		"turn": `"running":false`, "plan": `{"entries":[]}`, "subagents": `{"subagents":[]}`, "context": "{}",
	} {
		if got := beside(kind); !strings.Contains(got, want) {
			t.Errorf("%s = %s after a new start with no line yet, want %s", kind, got, want)
		}
	}
}

func TestALineThatComesWhileAPageJoins(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, person("d1", "Before."))
	l.reading = func() { l.say(programSession, person("d2", "Meanwhile.")) }
	joined := watch(t, newSource(t, l, agentstream.NewMemory()))
	page := newScreen(t).apply(joined.replay().Frames)
	joined.waitFor("the line that came meanwhile", page, func() bool { return strings.Contains(page.text(), "Meanwhile.") })
	page.want("user (message d1) (user ana@example.com)\n  text: Before.\nuser (message d2) (user ana@example.com)\n  text: Meanwhile.")

	other := startLauncher(t)
	other.say(programSession, person("d1", "Before."))
	other.reading = func() {
		other.say(programSession, person("d2", "In the old lines."))
		other.dropClients()
	}
	source := newSource(t, other, agentstream.NewMemory())
	v := watch(t, source)
	if _, err := source.Replay(t.Context(), dispatchSession); err == nil {
		t.Fatal("a join whose connection is lost succeeded")
	}
	other.mu.Lock()
	other.log, other.start, other.lines = "log-2", logStart+60_000, nil
	other.mu.Unlock()
	other.say(programSession, person("d3", "In the new lines."))
	newScreen(t).apply(v.replay().Frames).want("user (message d3) (user ana@example.com)\n  text: In the new lines.")
}

func TestAConnectionThatIsLostMissesNothing(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, claudeTurn[:6]...)
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	page := newScreen(t).apply(v.replay().Frames)
	v.losesItsAgent(l)
	v.stop()
	l.say(programSession, claudeTurn[6:]...)
	page.apply(watch(t, source).replay().Frames).want(claudeShown)
}

func TestAViewJoinsAgainAfterALossAndReadsOnlyWhatIsMissing(t *testing.T) {
	t.Parallel()
	missing := []string{turnStarted("t9"), person("d9", "While it was away."), person("d91", "And this."), person("d92", "And that."), said("m9", "An "), said("m9", "answer."), turnEnded("t9", "end_turn")}
	for name, lost := range map[string]struct {
		lived     time.Duration
		meanwhile func(*launcher)
		again     bool
	}{
		"lines came meanwhile":      {joinTimeout, func(l *launcher) { l.say(programSession, missing...) }, true},
		"no line came":              {joinTimeout, func(*launcher) {}, true},
		"it was lost at once":       {joinTimeout / 2, func(l *launcher) { l.say(programSession, missing...) }, true},
		"the program started again": {joinTimeout, func(l *launcher) { l.mu.Lock(); l.log = "log-2"; l.mu.Unlock() }, false},
		"lines are gone":            {joinTimeout, func(l *launcher) { l.say(programSession, missing...); l.drop(int64(len(l.lines) - 2)) }, false},
		"lines go while they are read": {joinTimeout, func(l *launcher) {
			had := int64(len(l.lines))
			l.say(programSession, missing...)
			l.mu.Lock()
			l.partBytes = 1
			l.mu.Unlock()
			l.onRead(func(int) { l.drop(had + 2) })
		}, false},
		"more came than a view can keep": {joinTimeout, func(l *launcher) { l.say(programSession, slices.Repeat(missing, 9)...) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.say(programSession, longConversation(8)...)
			source := newSource(t, l, agentstream.NewMemory())
			fake := source.clock.(*clocktest.Fake)
			began := fake.Now()
			v := watch(t, source)
			page := newScreen(t).apply(v.replay().Frames)
			source.longRead, source.rows = 3000, 1
			reads, _ := l.counted()
			fake.Advance(lost.lived)
			l.away(func() { lost.meanwhile(l) })
			if lost.lived < joinTimeout {
				next := fake.AwaitArmed(t, "the pause before the next dial", 1)[0]
				if _, dials := l.counted(); dials != 1 || next.Sub(began) < 10*time.Second {
					t.Errorf("after %d dials the next one comes %s after the page opened, want 10 s after the first", dials, next.Sub(began))
				}
				fake.Set(next)
			}
			ended := func() bool {
				v.mu.Lock()
				defer v.mu.Unlock()
				return v.ended == 1
			}
			if !lost.again {
				testwait.Eventually(t, "the view ends", ended)
				return
			}
			testwait.Eventually(t, "the view has joined again", func() bool {
				_, dials := l.counted()
				return dials == 2 && source.view(dispatchSession).joined() != nil
			})
			if name == "lines came meanwhile" {
				v.waitFor("the lines of the loss, with no line after them", page, func() bool { return strings.Contains(page.text(), "An answer.") })
			}
			l.say(programSession, person("d10", "And it goes on."))
			v.waitFor("the lines after the loss", page, func() bool { return strings.Contains(page.text(), "And it goes on.") })
			whole := newSource(t, l, agentstream.NewMemory())
			page.want(newScreen(t).apply(watch(t, whole).replay().Frames).text())
			if after, _ := l.counted(); ended() || after-reads > 2 {
				t.Errorf("the loss ended the view: %t, and it cost %d reads with those of a second viewer", ended(), after-reads)
			}
		})
	}
}

func TestLinesThatALostConnectionStillHeldAreNotLost(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, person("d1", "One."))
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	page := newScreen(t).apply(v.replay().Frames)
	source.clock.(*clocktest.Fake).Advance(joinTimeout)
	view := source.view(dispatchSession)
	conn := view.joined().conn
	view.mu.Lock()
	for i := range 200 {
		l.say(programSession, said("m1", fmt.Sprintf("%d ", i)))
	}
	l.dropClients()
	<-conn.Done()
	time.Sleep(20 * time.Millisecond)
	view.mu.Unlock()
	opened := newScreen(t).apply(watch(t, source).replay().Frames)
	l.say(programSession, person("d2", "Two."))
	v.waitFor("the lines after the loss", page, func() bool { return strings.Contains(page.text(), "Two.") })
	page.want(newScreen(t).apply(watch(t, newSource(t, l, agentstream.NewMemory())).replay().Frames).text())
	if !strings.Contains(opened.text(), "One.") {
		t.Errorf("a page that opened during the loss shows:\n%s", opened.text())
	}
}

func TestAViewWhoseConnectionIsLostShowsNothing(t *testing.T) {
	t.Parallel()
	lost := &view{source: newSource(t, startLauncher(t), agentstream.NewMemory())}
	if answer, lists := lost.replay(); answer != nil || lists != nil {
		t.Errorf("a view without a conversation replayed %s", answer)
	}
	lost.send()
	if lost.sent != 0 {
		t.Errorf("a view without a conversation sent its lines up to %d", lost.sent)
	}
}

func TestALineThatIsMissingForGoodHoldsNothingUp(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, person("d1", "One."))
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	page := newScreen(t).apply(v.replay().Frames)
	l.mu.Lock()
	l.lines = append(l.lines, nil)
	reads := l.reads
	l.mu.Unlock()
	for _, words := range []string{"Three.", "Four."} {
		l.say(programSession, person(words, words))
		v.waitFor("the lines after the missing one", page, func() bool { return strings.Contains(page.text(), words) })
	}
	l.mu.Lock()
	dials, asked := l.dials, l.reads-reads
	l.mu.Unlock()
	if dials != 1 || asked > 1 {
		t.Errorf("the missing line cost %d joins and %d reads, want 1 and at most 1", dials, asked)
	}
	v.losesItsAgent(l)
	v.stop()
	newScreen(t).apply(watch(t, source).replay().Frames).want(page.text())
}

func TestAllPagesOfOneAgentShareOneConnection(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, claudeTurn...)
	source := newSource(t, l, agentstream.NewMemory())
	first, second := watch(t, source), watch(t, source)
	first.replay()
	newScreen(t).apply(second.replay().Frames).want(claudeShown)
	if _, earlier := page(t, source, place{log: "log-1", line: int64(len(claudeTurn)), picture: noPicture}.cursor()); earlier != "" {
		t.Errorf("earlier = %q", earlier)
	}
	l.mu.Lock()
	dials, clients := l.dials, len(l.clients)
	l.mu.Unlock()
	if dials != 1 || clients != 1 {
		t.Errorf("%d connections were made and %d stand, want one", dials, clients)
	}
	first.stop()
	l.say(programSession, person("d2", "Still here?"))
	page := newScreen(t)
	second.waitFor("the second page goes on when the first leaves", page, func() bool { return strings.Contains(page.text(), "Still here?") })
}

func TestOnlyTheAgentsOwnLinesAreShown(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.leaks = true
	foreign := func(words string) []string {
		return []string{
			person("d9", words), said("x1", words), `{"sessionUpdate":"usage_update","used":9,"size":10}`,
			`{"sessionUpdate":"plan","entries":[{"content":"` + words + `","priority":"high","status":"pending"}]}`,
			`{"sessionUpdate":"session_message","messageId":"x2","senderSessionId":"stranger","recipientSessionId":"root","content":[{"type":"text","text":"` + words + `"}]}`,
		}
	}
	l.say("stranger", foreign("Not yours.")...)
	l.say(programSession, said("m1", "Yours."))
	l.state = []json.RawMessage{json.RawMessage(`{"sessionId":"stranger","update":` + foreign("Not yours.")[3] + `,"_meta":{"dev.theorem.legion/line":4,"dev.theorem.legion/at":5}}`)}
	source := newSource(t, l, agentstream.NewMemory())
	v := watch(t, source)
	shown := newScreen(t).apply(v.replay().Frames)
	l.say("stranger", foreign("Not yours either.")...)
	l.say(programSession, person("d1", "Go on."))
	v.waitFor("the agent's next line", shown, func() bool { return strings.Contains(shown.text(), "Go on.") })
	older, _ := page(t, source, place{log: "log-1", line: 13, picture: noPicture}.cursor())
	for _, frame := range slices.Concat(v.live(), older) {
		if strings.Contains(string(frame), "Not yours") {
			t.Errorf("a line of another session is in %s", frame)
		}
	}
	beside, _ := json.Marshal(shown.state)
	if strings.Contains(string(beside), "Not yours") || shown.state["context"]["tokens"] != nil || strings.Contains(shown.text(), "Not yours") {
		t.Errorf("the page has what another session said: %s\n%s", beside, shown.text())
	}
	ofAnother := place{log: "log-of-another-agent", line: 3, picture: noPicture}.cursor()
	if answer, err := source.History(t.Context(), dispatchSession, ofAnother); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("a place that another agent's page gave answered %s, %v", answer, err)
	}
}

func TestAStop(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		asked, ends string
		want        string
		cancels     int
	}{
		"of the turn that runs":                       {"t1", "cancelled", `{"outcome":"stopped","v":1,"withdrawn":[]}`, 1},
		"of a turn that ends by itself in the moment": {"t1", "end_turn", `{"outcome":"nothing_to_stop","v":1}`, 1},
		"of a turn that has ended":                    {"t0", "", `{"outcome":"nothing_to_stop","v":1}`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.say(programSession, turnStarted("t0"), turnEnded("t0", "end_turn"), turnStarted("t1"))
			source := newSource(t, l, agentstream.NewMemory())
			answers := make(chan string, 1)
			go func() {
				answer, err := source.Interrupt(t.Context(), t.Context(), dispatchSession, row.asked, ana)
				answers <- fmt.Sprint(string(answer), err)
			}()
			stops := func() []string {
				l.mu.Lock()
				defer l.mu.Unlock()
				return slices.Clone(l.cancels)
			}
			if row.cancels != 0 {
				testwait.Eventually(t, "the stop reaches the launcher", func() bool { return len(stops()) != 0 })
				select {
				case answer := <-answers:
					t.Fatalf("the stop is confirmed before the turn ended: %s", answer)
				default:
				}
				l.say(programSession, turnEnded("t1", row.ends))
			}
			if got := testwait.Receive(t, "the answer", answers); got != row.want+"<nil>" {
				t.Errorf("answer = %s, want %s", got, row.want)
			}
			if got := stops(); len(got) != row.cancels || row.cancels != 0 && got[0] != "write "+ana+" stops root t1" {
				t.Errorf("the launcher got %q", got)
			}
		})
	}
}

type readAtOnce struct {
	io.ReadWriteCloser
	from *atomic.Bool
	rest io.Reader
}

func (r *readAtOnce) Read(b []byte) (int, error) {
	if r.rest == nil && r.from.Load() {
		rest, _ := io.ReadAll(r.ReadWriteCloser)
		r.rest = bytes.NewReader(rest)
	}
	if r.rest != nil {
		return r.rest.Read(b)
	}
	return r.ReadWriteCloser.Read(b)
}

func TestAStopThatIsTheLastThingAnAgentConfirms(t *testing.T) {
	t.Parallel()
	for range 20 {
		l := startLauncher(t)
		l.say(programSession, turnStarted("t1"))
		source := newSource(t, l, agentstream.NewMemory())
		var stopped atomic.Bool
		dial := source.dial
		source.dial = func(ctx context.Context, sessionID string) (io.ReadWriteCloser, error) {
			rw, err := dial(ctx, sessionID)
			return &readAtOnce{ReadWriteCloser: rw, from: &stopped}, err
		}
		go func() {
			testwait.Eventually(t, "the stop reaches the agent", func() bool {
				l.mu.Lock()
				defer l.mu.Unlock()
				return len(l.cancels) == 1
			})
			stopped.Store(true)
			l.say(programSession, append(slices.Repeat([]string{said("m1", "On the way. ")}, 200), turnEnded("t1", "cancelled"))...)
			l.dropClients()
		}()
		if answer, err := source.Interrupt(t.Context(), t.Context(), dispatchSession, "t1", ana); err != nil || !strings.Contains(string(answer), string(agentstream.Stopped)) {
			t.Fatalf("the stop answered %s, %v, want %s", answer, err, agentstream.Stopped)
		}
	}
}

func TestAStopThatNobodyConfirms(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"))
	source := newSource(t, l, agentstream.NewMemory())
	reply, giveUp := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer giveUp()
	if answer, err := source.Interrupt(t.Context(), reply, dispatchSession, "t1", ana); !errors.Is(err, agentstream.ErrNoAnswer) {
		t.Errorf("the stop answered %s, %v, want %v", answer, err, agentstream.ErrNoAnswer)
	}
}

func TestAPageNeverPassesTheLimits(t *testing.T) {
	t.Parallel()
	calls := func(update, status, path string) []string {
		lines := make([]string, 205)
		for i := range lines {
			lines[i] = fmt.Sprintf(`{"sessionUpdate":%q,"toolCallId":"c%d","name":"read","title":"Read","status":%q,"rawInput":{"path":%q}}`, update, i, status, path)
		}
		return lines
	}
	long := strings.Repeat("p", 3000)
	interleaved := []string{said("m1", "word ")}
	for i := range 220 {
		interleaved = append(interleaved, person(fmt.Sprint("d", i), "And this."), said("m1", "word "))
	}
	ends := calls("tool_call_update", "completed", "p")
	blocks := make([]string, 40)
	for i := range blocks {
		blocks[i] = fmt.Sprintf(`{"type":"text","text":%q}`, strings.Repeat("a", 16_000))
	}
	control, _ := json.Marshal(strings.Repeat("\x01", 16_000))
	for name, lines := range map[string][]string{
		"205 calls at once":                   slices.Concat(calls("tool_call", "pending", "p"), calls("tool_call_update", "completed", "p")),
		"205 calls with later arguments":      slices.Concat(calls("tool_call", "pending", "p"), calls("tool_call_update", "in_progress", long), calls("tool_call_update", "completed", long)),
		"205 calls with words between":        slices.Concat([]string{said("m1", "word ")}, calls("tool_call", "pending", "p"), ends[:10], []string{said("m1", "word ")}, ends[10:]),
		"a reply with 220 messages in it":     interleaved,
		"a message of 40 blocks":              {fmt.Sprintf(`{"sessionUpdate":"user_message_chunk","messageId":"d1","content":[%s]}`, strings.Join(blocks, ","))},
		"a message of 40 parts":               slices.Repeat([]string{person("d1", strings.Repeat("a", 16_000))}, 40),
		"a message of control characters":     slices.Repeat([]string{fmt.Sprintf(`{"sessionUpdate":"user_message_chunk","messageId":"d1","content":{"type":"text","text":%s}}`, control)}, 8),
		"a message of 20,000 parts of 1 rune": slices.Repeat([]string{fmt.Sprintf(`{"sessionUpdate":"user_message_chunk","messageId":"d1","content":[%s]}`, strings.Join(slices.Repeat([]string{`{"type":"text","text":"a"}`}, 1000), ","))}, 20),
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.say(programSession, slices.Concat([]string{turnStarted("t1")}, lines, []string{turnEnded("t1", "end_turn")})...)
			source := newSource(t, l, agentstream.NewMemory())
			replay := watch(t, source).replay()
			shown := newScreen(t).apply(replay.Frames)
			for before := (place{log: "log-1", picture: noPicture}).cursor(); before != ""; {
				var frames []json.RawMessage
				frames, before = page(t, source, before)
				shown.apply(frames)
			}
			if got, want := strings.Count(shown.text(), "word "), strings.Count(strings.Join(lines, ""), "word "); got != want {
				t.Errorf("%d words of the reply are left of %d", got, want)
			}
			if !strings.HasPrefix(name, "205 calls") {
				return
			}
			if got := len(shown.results); got != 205 {
				t.Errorf("%d results of 205 calls", got)
			}
			if got := strings.Count(shown.text(), "  read "); got != 205 {
				t.Errorf("%d calls of 205", got)
			}
		})
	}
}

func TestAPageOpenedInALongOutputShowsHowItsCallEnds(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, turnStarted("t1"), asked("make"))
	for range 30 {
		l.say(programSession, printed("make", strings.Repeat("x", 300)))
	}
	l.partBytes = 1000
	viewer := watch(t, shortSource(t, l))
	shown := newScreen(t).apply(viewer.replay().Frames)
	l.say(programSession, `{"sessionUpdate":"tool_call_update","toolCallId":"make","status":"completed"}`, turnEnded("t1", "end_turn"))
	viewer.waitFor("the end of the turn", shown, func() bool { return shown.state["turn"]["running"] == false })
	if text := shown.text(); !strings.Contains(text, "result make ok: ") {
		t.Errorf("the page shows\n%.300s", text)
	}
}

func TestAStopEndsEveryCallOfALongTurn(t *testing.T) {
	t.Parallel()
	const beforeOpen, whileOpen, afterEarlierRows, andNothingIsReadable = 0, 1, 2, 3
	for name, stopped := range map[string]int{
		"before a page opens": beforeOpen, "while a page is open": whileOpen, "after a page read the earlier rows": afterEarlierRows,
		"after that, and the launcher refuses to give lines": andNothingIsReadable,
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.say(programSession, turnStarted("t0"), asked("watch"), turnEnded("t0", "end_turn"),
				turnStarted("t1"), said("m1", "I run them."), asked("noisy"), asked("silent"), asked("early"), asked("done"))
			l.partBytes = 1000
			for i := range 30 {
				l.say(programSession, printed("noisy", strings.Repeat("x", 300)))
				if i == 25 {
					l.say(programSession, printed("watch", "tick"))
				}
				if call := map[int]string{3: "early", 20: "done"}[i]; call != "" {
					l.say(programSession, fmt.Sprintf(`{"sessionUpdate":"tool_call_update","toolCallId":%q,"status":"completed"}`, call))
				}
			}
			source := shortSource(t, l)
			source.rows = 2
			viewer := watch(t, source)
			if stopped == beforeOpen {
				l.say(programSession, turnEnded("t1", "cancelled"))
			}
			replay := viewer.replay()
			shown := newScreen(t).apply(replay.Frames)
			if replay.Earlier == nil {
				t.Fatal("the replay does not say that there is more")
			}
			earlier := *replay.Earlier
			if stopped >= afterEarlierRows {
				if failed := failedCalls(t, shown, source, earlier); len(failed) != 0 {
					t.Errorf("before the stop the pages say that %q failed", failed)
				}
				earlier = ""
			}
			if stopped == andNothingIsReadable {
				l.mu.Lock()
				l.refusals = 1000
				l.mu.Unlock()
			}
			if stopped != beforeOpen {
				l.say(programSession, turnEnded("t1", "cancelled"))
				viewer.waitFor("the end of the turn", shown, func() bool { return shown.state["turn"]["running"] == false })
			}
			if failed := failedCalls(t, shown, source, earlier); !slices.Equal(failed, []string{"noisy", "silent"}) {
				t.Errorf("the page and its earlier rows say that %q failed", failed)
			}
			if text := shown.text(); !strings.Contains(text, "result silent failed: Stopped before it ended.") || !strings.Contains(text, "result done") {
				t.Errorf("the page shows\n%.900s", text)
			}
		})
	}
}

func TestAPageWithAStopKeepsTheWholeOutputOfAnotherCall(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.partBytes = 1
	l.say(programSession, turnStarted("t1"), asked("open"), asked("done"), printed("done", "one "), person("d1", "And this."), person("d2", "And that."),
		printed("done", "two"), `{"sessionUpdate":"tool_call_update","toolCallId":"done","status":"completed"}`, person("d3", "Stop."), turnEnded("t1", "cancelled"))
	source := newSource(t, l, agentstream.NewMemory())
	source.rows = 3
	replay := watch(t, source).replay()
	earlier := ""
	if replay.Earlier != nil {
		earlier = *replay.Earlier
	}
	shown := newScreen(t).apply(replay.Frames)
	if failed := failedCalls(t, shown, source, earlier); !slices.Equal(failed, []string{"open"}) {
		t.Errorf("the page and its earlier rows say that %q failed", failed)
	}
	if text := shown.text(); !strings.Contains(text, "result done ok: one two\n") {
		t.Errorf("the page shows\n%s", text)
	}
}

func TestAStopEndsNoCallOfAnEarlierTurn(t *testing.T) {
	t.Parallel()
	for name, open := range map[string]bool{"before a page opens": false, "while a page is open": true} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.partBytes = 600
			for _, turn := range []string{"t1", "t2"} {
				l.say(programSession, turnStarted(turn))
				if turn == "t1" {
					l.say(programSession, asked("watch"))
				}
				for i := range 8 {
					l.say(programSession, person(fmt.Sprint(turn, "d", i), "More."), said(fmt.Sprint(turn, "m", i), "Yes."))
				}
				if turn == "t1" {
					l.say(programSession, turnEnded(turn, "end_turn"))
				}
			}
			source := newSource(t, l, agentstream.NewMemory())
			source.rows = 2
			viewer := watch(t, source)
			stop := []string{turnEnded("t2", "cancelled"), person("d3", "Next")}
			if !open {
				l.say(programSession, stop...)
			}
			replay := viewer.replay()
			shown := newScreen(t).apply(replay.Frames)
			if open {
				l.say(programSession, stop...)
				viewer.waitFor("the message after the stop", shown, func() bool { return strings.Contains(shown.text(), "Next") })
			}
			if failed := failedCalls(t, shown, source, *replay.Earlier); len(failed) != 0 || !strings.Contains(shown.text(), `"watch"`) {
				t.Errorf("%q failed, and the page shows\n%s", failed, shown.text())
			}
		})
	}
}

func TestAStopEndsMoreCallsThanAPageHolds(t *testing.T) {
	t.Parallel()
	for name, partBytes := range map[string]int{"all in one read": 1 << 20, "with calls that began before the lines read": 4000} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			l.partBytes = partBytes
			l.say(programSession, turnStarted("t1"), said("m1", "I run them."))
			for i := range 605 {
				l.say(programSession, asked(fmt.Sprint("c", i)))
			}
			l.say(programSession, turnEnded("t1", "cancelled"))
			source := newSource(t, l, agentstream.NewMemory())
			replay := watch(t, source).replay()
			shown := newScreen(t).apply(replay.Frames)
			if failed := failedCalls(t, shown, source, *replay.Earlier); len(failed) != 605 {
				t.Errorf("%d of 605 calls ended with the stop", len(failed))
			}
			if got := strings.Count(shown.text(), "  bash "); got != 605 {
				t.Errorf("%d calls of 605", got)
			}
		})
	}
}

func asked(call string) string {
	return fmt.Sprintf(`{"sessionUpdate":"tool_call","toolCallId":%q,"name":"bash","status":"pending","rawInput":{"command":%q}}`, call, call)
}

func failedCalls(t *testing.T, shown *screen, source *Source, before string) []string {
	t.Helper()
	failed := map[string]bool{}
	for id, frame := range shown.results {
		failed[id] = frame.Result.IsError
	}
	for before != "" {
		frames, earlier := page(t, source, before)
		if earlier == before {
			t.Fatalf("the page before %q names itself", before)
		}
		before = earlier
		shown.apply(frames)
		for _, raw := range frames {
			var frame shownFrame
			if err := json.Unmarshal(raw, &frame); err != nil {
				t.Fatal(err)
			}
			if frame.Kind == "tool-result" {
				failed[frame.Result.ID] = failed[frame.Result.ID] || frame.Result.IsError
			}
		}
	}
	maps.DeleteFunc(failed, func(_ string, isError bool) bool { return !isError })
	return slices.Sorted(maps.Keys(failed))
}

func TestTheConversationEndsWhereTheLauncherDroppedOldLines(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		before, after int64
		want          string
	}{
		"nowhere":                                 {0, 0, "Ask 1 Answer 1 Ask 2 Answer 2 Ask 3 Answer 3 Ask 4 Answer 4 Ask 5 Answer 5 Ask 6 Answer 6"},
		"before a page opened":                    {4, 4, "Ask 3 Answer 3 Ask 4 Answer 4 Ask 5 Answer 5 Ask 6 Answer 6"},
		"while a page is open":                    {0, 4, "Ask 3 Answer 3 Ask 4 Answer 4 Ask 5 Answer 5 Ask 6 Answer 6"},
		"all that are earlier than an open page":  {0, 8, "Ask 5 Answer 5 Ask 6 Answer 6"},
		"and some of those that the page has too": {0, 10, "Ask 5 Answer 5 Ask 6 Answer 6"},
	} {
		t.Run(name, func(t *testing.T) {
			l := startLauncher(t)
			for i := range 6 {
				l.say(programSession, person(fmt.Sprint("d", i+1), fmt.Sprint("Ask ", i+1)), said(fmt.Sprint("m", i+1), fmt.Sprint("Answer ", i+1)))
			}
			l.drop(row.before)
			source := newSource(t, l, agentstream.NewMemory())
			source.rows = 4
			replay := watch(t, source).replay()
			if replay.Earlier == nil {
				t.Fatal("the replay does not say that there is more")
			}
			l.drop(row.after)
			shown := newScreen(t).apply(replay.Frames)
			last := ""
			for before := *replay.Earlier; before != ""; {
				frames, earlier := page(t, source, before)
				if earlier == before {
					t.Fatalf("the page before %q names itself", before)
				}
				shown.apply(frames)
				last, before = before, earlier
			}
			answer, err := source.History(t.Context(), dispatchSession, last)
			if says := strings.Contains(string(answer), `"supported":false`); err != nil || says != (row.after > 0) {
				t.Errorf("the last page says that earlier turns cannot come: %t, %v", says, err)
			}
			if got := strings.Join(regexp.MustCompile("(Ask|Answer) [0-9]").FindAllString(shown.text(), -1), " "); got != row.want {
				t.Errorf("the whole conversation is %q, want %q", got, row.want)
			}
		})
	}
}

func TestAViewWhoseStartTheLauncherDroppedHasNoEarlierTurns(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, person("d1", "Ask 1"), said("m1", "Answer 1"), person("d2", "Ask 2"), said("m2", "Answer 2"))
	l.drop(2)
	source := newSource(t, l, agentstream.NewMemory())
	if replay := watch(t, source).replay(); replay.Earlier != nil || replay.fromTheStart {
		t.Fatalf("the view says where earlier turns are, or that this is all: %v", replay.fromTheStart)
	}
	answer, err := source.History(t.Context(), dispatchSession, contracts.AgentStreamHistoryProbe)
	if err != nil || !strings.Contains(string(answer), `"supported":false`) {
		t.Errorf("the page asks for earlier turns and gets %s, %v, want that none can come", answer, err)
	}
}

func TestASubagentThatStartedAfterTheDroppedLinesIsWhole(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, person("d1", "Ask 1"), said("m1", "Answer 1"))
	l.say("counter", person("k1", "Count."), said("k2", "Three."))
	l.drop(2)
	source := newSource(t, l, agentstream.NewMemory())
	watch(t, source).replay()
	answer, err := source.History(t.Context(), dispatchSession, place{log: "log-1", picture: noPicture, session: "counter"}.cursor())
	if err != nil || !strings.Contains(string(answer), "Count.") || strings.Contains(string(answer), "supported") {
		t.Errorf("the subagent's conversation is %s, %v, want its rows and no word of missing ones", answer, err)
	}
}

func TestAPlaceThatNoPageGaveOut(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.say(programSession, `{"sessionUpdate":"user_message_chunk","messageId":"d1","content":{"type":"image","mimeType":"image/png","data":"YQ=="}}`)
	source := newSource(t, l, agentstream.NewMemory())
	watch(t, source).replay()
	for _, at := range []place{
		{log: "log-1", line: 1, picture: -2, session: programSession},
		{log: "log-1", line: 1, offset: -1, session: programSession},
		{log: "log-1", line: -1, picture: noPicture},
	} {
		if answer, err := source.History(t.Context(), dispatchSession, at.cursor()); err == nil {
			t.Errorf("History(%q) = %s", at.cursor(), answer)
		}
	}
}

func TestATerminalsViewDialsNothing(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	plugin := agentstream.NewMemory()
	plugin.SetReplay(dispatchSession, agentstream.Frame(`{"v":1,"session_id":"`+dispatchSession+`","frames":[]}`))
	plugin.SetHistory(dispatchSession, contracts.AgentStreamHistoryProbe, agentstream.Frame(`{"v":1,"kind":"history","session_id":"`+dispatchSession+`","frames":[]}`))
	plugin.SetInterrupt(dispatchSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	source := newSource(t, l, plugin)
	v := watch(t, source)
	v.replay()
	for _, before := range []string{contracts.AgentStreamHistoryProbe, "a-place-of-the-plugin", place{log: "log-1", line: 1, picture: noPicture}.cursor()} {
		plugin.SetHistory(dispatchSession, before, agentstream.Frame(`{"v":1,"kind":"history","session_id":"`+dispatchSession+`","frames":[]}`))
		_, _ = source.History(t.Context(), dispatchSession, before)
	}
	_, _ = source.Interrupt(t.Context(), t.Context(), dispatchSession, "t1", ana)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.dials != 0 {
		t.Errorf("a session whose plugin answers was dialed %d times over ACP", l.dials)
	}
}

func TestASessionNobodyServesKeepsTodaysStream(t *testing.T) {
	t.Parallel()
	l := startLauncher(t)
	l.gone = true
	memory := agentstream.NewMemory()
	memory.SetReplay(dispatchSession, agentstream.Frame(`{"v":1,"session_id":"`+dispatchSession+`","frames":[]}`))
	source := newSource(t, l, memory)
	v := watch(t, source)
	if replay := v.replay(); replay.Conversation.ID != "" {
		t.Errorf("the replay is not the plugin's: %+v", replay)
	}
	memory.Publish(dispatchSession, agentstream.Frame(`{"v":1,"kind":"turn"}`))
	testwait.Eventually(t, "the plugin's frame reaches the page", func() bool { return len(v.live()) == 1 })
	if _, err := source.History(context.Background(), dispatchSession, "probe"); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("the probe answered %v, and the plugin here serves no history", err)
	}
}
