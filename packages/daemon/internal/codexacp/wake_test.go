package codexacp

import (
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testlog"
)

type wakeFixture struct {
	Adapter string `json:"adapter"`
	Codex   string `json:"codex"`
	Updates map[string]struct {
		Kind   string          `json:"kind"`
		Params json.RawMessage `json:"params"`
	} `json:"updates"`
}

func readWakeFixture(t *testing.T) wakeFixture {
	t.Helper()
	name := filepath.Join("testdata", "updates-"+Pinned+".json")
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read the updates recorded against codex-acp %s: %v", Pinned, err)
	}
	var file wakeFixture
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if file.Adapter != Pinned {
		t.Fatalf("%s holds the updates of codex-acp %s, and this profile is pinned to %s", name, file.Adapter, Pinned)
	}
	return file
}

func recordedUpdate(t *testing.T, name string) Update {
	t.Helper()
	one, ok := readWakeFixture(t).Updates[name]
	if !ok {
		t.Fatalf("the recorded updates hold no %s", name)
	}
	return Update{Kind: one.Kind, Raw: one.Params}
}

func editedUpdate(t *testing.T, u Update, change func(update map[string]any)) Update {
	t.Helper()
	var params map[string]any
	if err := json.Unmarshal(u.Raw, &params); err != nil {
		t.Fatalf("read the recorded params: %v", err)
	}
	update, ok := params["update"].(map[string]any)
	if !ok {
		t.Fatalf("the recorded params hold no update object: %s", u.Raw)
	}
	change(update)
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("write the edited params: %v", err)
	}
	return Update{Kind: u.Kind, Raw: raw}
}

func rawInputOf(t *testing.T, update map[string]any) map[string]any {
	t.Helper()
	input, ok := update["rawInput"].(map[string]any)
	if !ok {
		t.Fatalf("the recorded tool call holds no rawInput object: %v", update)
	}
	return input
}

func newWakes(t *testing.T) (*Wakes, *testlog.Buffer) {
	t.Helper()
	lines := &testlog.Buffer{}
	return New(slog.New(slog.NewJSONHandler(lines, &slog.HandlerOptions{Level: slog.LevelDebug})), t.TempDir()), lines
}

func wakeLogLines(t *testing.T, lines *testlog.Buffer, level string, parts ...string) []string {
	t.Helper()
	var found []string
	for _, line := range strings.Split(lines.String(), "\n") {
		if !strings.Contains(line, `"level":"`+level+`"`) {
			continue
		}
		holds := true
		for _, part := range parts {
			if !strings.Contains(line, part) {
				holds = false
				break
			}
		}
		if holds {
			found = append(found, line)
		}
	}
	return found
}

func requireDue(t *testing.T, w *Wakes) string {
	t.Helper()
	text, due := w.Due()
	if !due {
		t.Fatal("no wake is due")
	}
	return text
}

func requireNothingDue(t *testing.T, w *Wakes) {
	t.Helper()
	if text, due := w.Due(); due {
		t.Fatalf("a wake is due and starts a turn saying %q", text)
	}
}

func requireSays(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if !strings.Contains(text, part) {
			t.Errorf("the wake does not say %q:\n%s", part, text)
		}
	}
}

func requireSaysNothingOf(t *testing.T, text string, parts ...string) {
	t.Helper()
	for _, part := range parts {
		if strings.Contains(text, part) {
			t.Errorf("the wake says %q, which no ended item calls for:\n%s", part, text)
		}
	}
}

func TestARecordedBackgroundCommandsEndStartsOneWakeThatNamesIt(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	w.Update(recordedUpdate(t, "command-spawned"))
	if running := w.Running(); len(running) != 1 || running[0] != "async-job" {
		t.Fatalf("Running() is %v while the spawned command runs", running)
	}
	w.Update(recordedUpdate(t, "command-completed"))
	text := requireDue(t, w)
	requireSays(t, text, "while you were idle", "sleep 6; echo finished-6", "completed", "write_stdin")
	requireSaysNothingOf(t, text, "wait_agent", "subagent")
	requireNothingDue(t, w)
	if running := w.Running(); len(running) != 0 {
		t.Errorf("Running() is %v once the command ended", running)
	}
}

func TestARecordedSubagentsEndStartsOneWakeThatNamesIt(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	w.Update(recordedUpdate(t, "subagent-started"))
	if running := w.Running(); len(running) != 1 || running[0] != "subagent" {
		t.Fatalf("Running() is %v while the child runs", running)
	}
	w.Update(recordedUpdate(t, "subagent-completed"))
	text := requireDue(t, w)
	requireSays(t, text, "while you were idle", "/root/child_1", "completed", "wait_agent")
	requireSaysNothingOf(t, text, "write_stdin")
	requireNothingDue(t, w)
	if running := w.Running(); len(running) != 0 {
		t.Errorf("Running() is %v once the child ended", running)
	}
}

func TestAnEndOfWorkThisProcessDidNotSeeStartStartsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, update, id string }{
		{"a background command", "command-completed", "call_bg_6"},
		{"a subagent", "subagent-completed", "01a2b656-1c8e-7b50-a7f3-8bb65d3dc8cd"},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, lines := newWakes(t)
			w.Update(recordedUpdate(t, row.update))
			requireNothingDue(t, w)
			if running := w.Running(); len(running) != 0 {
				t.Errorf("Running() is %v after an end with no start", running)
			}
			if found := wakeLogLines(t, lines, "DEBUG", row.id); len(found) == 0 {
				t.Errorf("no debug line names the end of %s this process did not see start:\n%s", row.id, lines.String())
			}
		})
	}
}

func TestARepeatedEndOfOneItemStartsOneWakeOnly(t *testing.T) {
	t.Parallel()
	w, lines := newWakes(t)
	w.Update(recordedUpdate(t, "command-spawned"))
	w.Update(recordedUpdate(t, "command-completed"))
	w.Update(recordedUpdate(t, "command-completed"))
	text := requireDue(t, w)
	if count := strings.Count(text, "sleep 6; echo finished-6"); count != 1 {
		t.Errorf("the wake names the command %d times:\n%s", count, text)
	}
	w.Update(recordedUpdate(t, "command-completed"))
	requireNothingDue(t, w)
	if found := wakeLogLines(t, lines, "DEBUG", "call_bg_6"); len(found) < 2 {
		t.Errorf("the repeated ends logged %d debug lines:\n%s", len(found), lines.String())
	}
}

func TestAnEndWhileATurnRunsIsDueWhenTheTurnEnds(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	w.Update(recordedUpdate(t, "command-spawned"))
	w.TurnStarted()
	w.Update(recordedUpdate(t, "command-completed"))
	requireNothingDue(t, w)
	w.TurnEnded()
	requireSays(t, requireDue(t, w), "sleep 6; echo finished-6", "completed")
	requireNothingDue(t, w)
}

func TestAReplayedHistoryArmsNothingAndStartsNothing(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	w.Replaying(true)
	w.Update(recordedUpdate(t, "subagent-started"))
	w.Update(recordedUpdate(t, "subagent-completed"))
	if running := w.Running(); len(running) != 0 {
		t.Errorf("Running() is %v while the stored conversation replays", running)
	}
	w.Replaying(false)
	requireNothingDue(t, w)
	if running := w.Running(); len(running) != 0 {
		t.Errorf("Running() is %v once the replay ended", running)
	}
	w.Update(recordedUpdate(t, "subagent-completed"))
	requireNothingDue(t, w)
}

func TestSeveralEndsTogetherStartOneWakeThatNamesEachOfThem(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	secondChild := func(u Update) Update {
		return editedUpdate(t, u, func(update map[string]any) {
			input := rawInputOf(t, update)
			input["agentThreadId"] = "01a2b656-1cfc-7dc2-88ac-a36aa44fb038"
			input["agentPath"] = "/root/child_2"
		})
	}
	started, completed := recordedUpdate(t, "subagent-started"), recordedUpdate(t, "subagent-completed")
	w.Update(started)
	w.Update(secondChild(started))
	w.Update(recordedUpdate(t, "command-spawned"))
	w.TurnStarted()
	w.Update(completed)
	w.Update(secondChild(completed))
	w.Update(recordedUpdate(t, "command-completed"))
	requireNothingDue(t, w)
	w.TurnEnded()
	text := requireDue(t, w)
	requireSays(t, text, "/root/child_1", "/root/child_2", "sleep 6; echo finished-6", "wait_agent", "write_stdin")
	if count := strings.Count(text, "\n"); count != 5 {
		t.Errorf("the wake holds %d line breaks, and three ended items need five:\n%s", count, text)
	}
	requireNothingDue(t, w)
}

func TestAnUnknownUpdateKindStartsNothingAndIsLoggedAtDebug(t *testing.T) {
	t.Parallel()
	w, lines := newWakes(t)
	w.Update(Update{Kind: "agent_message_chunk", Raw: json.RawMessage(
		`{"sessionId":"01a2b655-5f24-7c41-ae5b-fc86e8eed3c4","update":{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"hello"}}}`)})
	requireNothingDue(t, w)
	if running := w.Running(); len(running) != 0 {
		t.Errorf("Running() is %v after an update of a kind this profile does not read", running)
	}
	if found := wakeLogLines(t, lines, "DEBUG", "agent_message_chunk"); len(found) == 0 {
		t.Errorf("no debug line names the kind this profile does not read:\n%s", lines.String())
	}
	if found := wakeLogLines(t, lines, "WARN"); len(found) != 0 {
		t.Errorf("a kind this profile does not read logged a warning:\n%s", lines.String())
	}
}

func TestAnUpdateThisProfileReadsThatCannotBeReadStartsNothingAndIsLoggedAtWarn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		of   func(t *testing.T) Update
	}{
		{"a state that is no string", func(t *testing.T) Update {
			return editedUpdate(t, recordedUpdate(t, "command-completed"), func(update map[string]any) {
				update["state"] = 7
			})
		}},
		{"a state codex-acp does not send", func(t *testing.T) Update {
			return editedUpdate(t, recordedUpdate(t, "command-completed"), func(update map[string]any) {
				update["state"] = "finished"
			})
		}},
		{"a spawned command with no name", func(t *testing.T) Update {
			return editedUpdate(t, recordedUpdate(t, "command-spawned"), func(update map[string]any) {
				delete(update, "name")
			})
		}},
		{"a subagent tool call with no agentThreadId", func(t *testing.T) Update {
			return editedUpdate(t, recordedUpdate(t, "subagent-completed"), func(update map[string]any) {
				delete(rawInputOf(t, update), "agentThreadId")
			})
		}},
		{"a subagent's end with no turn", func(t *testing.T) Update {
			return editedUpdate(t, recordedUpdate(t, "subagent-completed"), func(update map[string]any) {
				update["toolCallId"] = "call_1"
			})
		}},
		{"params that are no object", func(t *testing.T) Update {
			return Update{Kind: "async_task_state_update", Raw: json.RawMessage(`["sessionId"]`)}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			w, lines := newWakes(t)
			w.Update(recordedUpdate(t, "command-spawned"))
			w.Update(recordedUpdate(t, "subagent-started"))
			lines.Reset()
			w.Update(row.of(t))
			requireNothingDue(t, w)
			if found := wakeLogLines(t, lines, "WARN"); len(found) != 1 {
				t.Errorf("the update logged %d warnings:\n%s", len(found), lines.String())
			}
		})
	}
}

func TestEachStateOfABackgroundCommandEndsItOrDoesNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		state string
		ends  bool
	}{{"running", false}, {"paused", false}, {"completed", true}, {"failed", true}, {"stopped", true}} {
		t.Run(row.state, func(t *testing.T) {
			w, _ := newWakes(t)
			w.Update(recordedUpdate(t, "command-spawned"))
			w.Update(editedUpdate(t, recordedUpdate(t, "command-completed"), func(update map[string]any) {
				update["state"] = row.state
			}))
			text, due := w.Due()
			if due != row.ends {
				t.Fatalf("the state %s made Due() answer %v, %v", row.state, text, due)
			}
			if !row.ends {
				if running := w.Running(); len(running) != 1 || running[0] != "async-job" {
					t.Errorf("Running() is %v while the command is %s", running, row.state)
				}
				return
			}
			requireSays(t, text, "sleep 6; echo finished-6", row.state)
			if running := w.Running(); len(running) != 0 {
				t.Errorf("Running() is %v once the command is %s", running, row.state)
			}
		})
	}
}

func TestEachActivityOfASubagentEndsItOrDoesNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		activity      string
		runs, collect bool
	}{{"started", true, false}, {"interacted", true, false}, {"completed", false, true}, {"interrupted", false, false}} {
		t.Run(row.activity, func(t *testing.T) {
			w, _ := newWakes(t)
			w.Update(recordedUpdate(t, "subagent-started"))
			w.Update(editedUpdate(t, recordedUpdate(t, "subagent-completed"), func(update map[string]any) {
				rawInputOf(t, update)["activityKind"] = row.activity
			}))
			if text, due := w.Due(); due != row.collect {
				t.Fatalf("the activity %s made Due() answer %v, %v", row.activity, text, due)
			}
			if running := w.Running(); (len(running) == 1 && running[0] == "subagent") != row.runs {
				t.Errorf("Running() is %v once the child is %s", running, row.activity)
			}
		})
	}
}

func TestOnlyAStartedActivityArmsASubagent(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	w.Update(editedUpdate(t, recordedUpdate(t, "subagent-started"), func(update map[string]any) {
		rawInputOf(t, update)["activityKind"] = "interacted"
	}))
	if running := w.Running(); len(running) != 0 {
		t.Errorf("Running() is %v after an interacted activity of a child this process did not see start", running)
	}
	w.Update(recordedUpdate(t, "subagent-completed"))
	requireNothingDue(t, w)
}

func TestASubagentThatAlreadyWokeStartsNoSecondTurn(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	w.Update(recordedUpdate(t, "subagent-started"))
	w.Update(recordedUpdate(t, "subagent-completed"))
	requireSays(t, requireDue(t, w), "/root/child_1")
	w.Update(recordedUpdate(t, "subagent-started"))
	w.Update(recordedUpdate(t, "subagent-completed"))
	requireNothingDue(t, w)
	if running := w.Running(); len(running) != 0 {
		t.Errorf("Running() is %v after the second start of a child that already ended", running)
	}
}

func TestRunningNamesTheWorkThatIsRunningNow(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	secondCommand := func(u Update) Update {
		return editedUpdate(t, u, func(update map[string]any) {
			update["asyncTaskId"] = "exec-06146d10-111c-46e3-84f3-9573d9730c81"
			update["name"] = "sleep 4; echo finished-4"
		})
	}
	spawned, completed := recordedUpdate(t, "command-spawned"), recordedUpdate(t, "command-completed")
	requireRunning := func(want ...string) {
		t.Helper()
		running := w.Running()
		if len(running) != len(want) {
			t.Fatalf("Running() is %v, and %v runs", running, want)
		}
		for i, kind := range want {
			if running[i] != kind {
				t.Fatalf("Running() is %v, and %v runs", running, want)
			}
		}
	}
	requireRunning()
	w.Update(spawned)
	w.Update(secondCommand(spawned))
	requireRunning("async-job")
	w.Update(recordedUpdate(t, "subagent-started"))
	requireRunning("async-job", "subagent")
	w.Update(completed)
	requireRunning("async-job", "subagent")
	w.Update(secondCommand(completed))
	requireRunning("subagent")
	w.Update(recordedUpdate(t, "subagent-completed"))
	requireRunning()
}

func TestGivenDropsTheEndsTheModelWasAlreadyGivenInTheTurn(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	w.Update(recordedUpdate(t, "command-spawned"))
	w.Update(recordedUpdate(t, "subagent-started"))
	w.TurnStarted()
	w.Update(recordedUpdate(t, "command-completed"))
	w.Update(recordedUpdate(t, "subagent-completed"))
	w.Given("call_bg_6", "no-such-item")
	w.TurnEnded()
	text := requireDue(t, w)
	requireSays(t, text, "/root/child_1", "wait_agent")
	requireSaysNothingOf(t, text, "sleep 6; echo finished-6", "write_stdin")
	requireNothingDue(t, w)
}

func TestGivenOfAnIDThatNamesNoKeptEndChangesNothing(t *testing.T) {
	t.Parallel()
	w, _ := newWakes(t)
	w.Update(recordedUpdate(t, "command-spawned"))
	w.Update(recordedUpdate(t, "subagent-started"))
	w.TurnStarted()
	w.Update(recordedUpdate(t, "command-completed"))
	w.Update(recordedUpdate(t, "subagent-completed"))
	w.Given("01a2b656-1c8e-7b50-a7f3-8bb65d3dc8cd", "call_spawn_1", "")
	w.TurnEnded()
	requireSays(t, requireDue(t, w), "sleep 6; echo finished-6", "/root/child_1")
	requireNothingDue(t, w)
}

func TestTheRecordedUpdatesCarryTheFieldNamesThisProfileReads(t *testing.T) {
	t.Parallel()
	for name, fields := range map[string][]string{
		"command-spawned":    {"update.asyncTaskId", "update.name"},
		"command-completed":  {"update.asyncTaskId", "update.state"},
		"subagent-started":   {"update.rawInput.agentThreadId", "update.rawInput.agentPath", "update.rawInput.activityKind", "update._meta.jetbrains.air.subagent"},
		"subagent-completed": {"update.toolCallId", "update.rawInput.agentThreadId", "update.rawInput.agentPath", "update.rawInput.activityKind", "update._meta.jetbrains.air.subagent"},
	} {
		t.Run(name, func(t *testing.T) {
			var params map[string]any
			if err := json.Unmarshal(recordedUpdate(t, name).Raw, &params); err != nil {
				t.Fatalf("read the recorded params: %v", err)
			}
			for _, field := range fields {
				at := params
				steps := strings.Split(field, ".")
				for _, step := range steps[:len(steps)-1] {
					below, ok := at[step].(map[string]any)
					if !ok {
						t.Fatalf("the update recorded as %s holds no %s object, so codex-acp %s renamed it", name, step, Pinned)
					}
					at = below
				}
				if _, ok := at[steps[len(steps)-1]]; !ok {
					t.Errorf("the update recorded as %s holds no %s, so codex-acp %s renamed it", name, field, Pinned)
				}
			}
		})
	}
}

func TestTheWakeTextIsTheOneThatRealModelsAnswered(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "wake-measured.json"))
	if err != nil {
		t.Fatal(err)
	}
	var measured struct {
		Answered []string `json:"answered"`
		Updates  []Update `json:"updates"`
		Text     string   `json:"text"`
	}
	if err := json.Unmarshal(data, &measured); err != nil {
		t.Fatal(err)
	}
	w, _ := newWakes(t)
	for _, u := range measured.Updates {
		w.Update(u)
	}
	if text, due := w.Due(); !due || text != measured.Text {
		t.Fatalf("this case now wakes Codex with %q (due %v). %v found both results with the recorded text %q. "+
			"Run the case with a real model before you record another text", text, due, measured.Answered, measured.Text)
	}
}
