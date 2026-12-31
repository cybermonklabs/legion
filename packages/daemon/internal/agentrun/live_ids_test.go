package agentrun_test

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	graphics "image"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

// TestMessageIDsOnCodex and TestMessageIDsOnClaudeCode show what the launcher counts on when it asks whether the agent
// has a message, and what no program promises: the saved conversation has each message in one row, under the ID that the
// launcher gave it. So they must run for each new version of a program, of its adapter or of the change that the image
// makes in the adapter. They fail with another version than the one that the image has.
func TestMessageIDsOnCodex(t *testing.T) {
	install, gateway, token := liveSettings(t, "LEGION_TEST_CODEX_ACP")
	wantPinned(t, "LEGION_TEST_CODEX", ".codex-pin")
	r := liveCodex(t, install, gateway, token, cmp.Or(os.Getenv("LEGION_TEST_MODEL_ROUTE"), "openai")+"/gpt-5.4-nano")
	r.keepsIDs(t, "codex/sessions/*/*/*/*.jsonl")
}

func TestMessageIDsOnClaudeCode(t *testing.T) {
	install, gateway, token := liveSettings(t, "LEGION_TEST_CLAUDE_ACP")
	wantPinned(t, "LEGION_TEST_CLAUDE", ".claude-code-pin")
	const adapter = "@agentclientprotocol/claude-agent-acp"
	var has struct{ Version string }
	var pins struct{ Dependencies map[string]string }
	installed, err := os.ReadFile(filepath.Join(install, "node_modules", adapter, "package.json"))
	manifest, failed := os.ReadFile("../../docker/claude-code-acp/package.json")
	if err := errors.Join(err, failed, json.Unmarshal(installed, &has), json.Unmarshal(manifest, &pins)); err != nil {
		t.Fatal(err)
	}
	if want := pins.Dependencies[adapter]; has.Version == "" || has.Version != want {
		t.Fatalf("the install has the version %q of the adapter, and the image %q", has.Version, want)
	}
	liveClaude(t, install, gateway, token, "anthropic/claude-haiku-5-5").keepsIDs(t, "claude/projects/*/*.jsonl")
}

// wantPinned wants that a variable names a program of the version in this file at the root of the repository.
func wantPinned(t *testing.T, variable, file string) {
	t.Helper()
	program := os.Getenv(variable)
	if program == "" {
		t.Skipf("%s names no program", variable)
	}
	version, err := exec.Command(program, "--version").Output()
	pin, failed := os.ReadFile(filepath.Join("../../../..", file))
	if err := errors.Join(err, failed); err != nil {
		t.Fatal(err)
	}
	if want := strings.Fields(string(pin))[0]; !slices.Contains(strings.Fields(string(version)), want) {
		t.Fatalf("%s is the version %s, and the image has %s", variable, bytes.TrimSpace(version), want)
	}
}

// keepsIDs sends messages in each way in which one can come into the conversation, and looks for their IDs in the
// program's files: at once, and again after a compaction and a death. saved is the pattern of those files.
func (r *liveRun) keepsIDs(t *testing.T, saved string) {
	const works = "Run exactly this shell command in the foreground, with a timeout of 60 seconds, and wait for it: sleep 8 && echo SLEPT. " +
		"Then answer with its output only."
	v, sent := r.join(t), make(map[string][]acp.ContentBlock)
	says := func(method, message string, blocks ...acp.ContentBlock) func() json.RawMessage {
		sent[message] = blocks
		return v.asks(method, message, blocks)
	}
	steers := func(message, text string) {
		t.Helper()
		var got legionacp.SteeringResult
		if err := json.Unmarshal(says(legionacp.MethodSteering, message, acp.TextBlock(text))(), &got); err != nil || got.Outcome != legionacp.OutcomeInjected {
			t.Fatalf("the message %s did not go into the turn: %+v, %v", message, got, err)
		}
	}
	wantKept := func(when string) {
		t.Helper()
		for message := range sent {
			if rows := r.rowsWith(t, saved, r.sent(t, message)); len(rows) != 1 {
				t.Errorf("%s, the message %s is in %d rows under the IDs %q, want 1: %q", when, message, len(rows), r.sent(t, message), rows)
			}
		}
	}

	const same = "Say the word FINCH only."
	says(acp.AgentMethodSessionPrompt, "a prompt", acp.TextBlock(same))()
	says(acp.AgentMethodSessionPrompt, "the same words again", acp.TextBlock(same))()
	var picture bytes.Buffer
	if err := png.Encode(&picture, graphics.NewGray(graphics.Rect(0, 0, 3000, 2000))); err != nil {
		t.Fatal(err)
	}
	says(acp.AgentMethodSessionPrompt, "a picture that is too large for the model", acp.TextBlock("Which color has this picture? Answer with one word."),
		acp.ImageBlock(base64.StdEncoding.EncodeToString(picture.Bytes()), "image/png"))()

	calls := v.saw("tool_call")
	over := says(acp.AgentMethodSessionPrompt, "a turn with a tool", acp.TextBlock(works))
	eventually(t, time.Minute, "the model did not call a tool", func() bool { return v.saw("tool_call") > calls })
	steers("while a tool runs", "Say also the word HERON.")
	steers("the same words while a tool runs", "Say also the word HERON.")
	over()

	chunks := v.saw("agent_message_chunk")
	over = says(acp.AgentMethodSessionPrompt, "a turn with a long answer", acp.TextBlock("Call no tool. Write all the numbers from 1 to 300, each spelled "+
		"out in English words on a line of its own."))
	eventually(t, time.Minute, "the model did not write", func() bool { return v.saw("agent_message_chunk") > chunks })
	steers("while the model writes", "Say also the word OWL.")
	steers("the same words while the model writes", "Say also the word OWL.")
	over()
	for message := range sent {
		eventually(t, time.Minute, "nobody said that the message "+message+" is saved", func() bool { return v.has(message + " is saved") })
	}
	wantKept("after the turns")

	// The launcher and the program die before the model reads a message. The next launcher gives it a turn of its own,
	// also after a compaction that a person orders first: the summary must not look like an answer.
	read := true
	for try := 1; read && try <= 5; try++ {
		calls, message := v.saw("tool_call"), fmt.Sprint("before a death ", try)
		says(acp.AgentMethodSessionPrompt, fmt.Sprint("a turn that dies ", try), acp.TextBlock(works))
		eventually(t, time.Minute, "the model did not call a tool", func() bool { return v.saw("tool_call") > calls })
		r.save(report()) // The launcher then owes no turn after the death.
		steers(message, "Say also the word WREN.")
		for deadline := time.Now().Add(time.Minute); !v.has(message+" is saved") && time.Now().Before(deadline); {
			time.Sleep(time.Millisecond)
		}
		r.dies(t)
		v = r.join(t)
		if read = r.shows(t, message).Read; read {
			continue
		}
		v.asks(acp.AgentMethodSessionPrompt, "the compaction", []acp.ContentBlock{acp.TextBlock("/compact")})()
		if read = !strings.HasSuffix(v.firstTurn(), `for "the compaction"`); read {
			continue
		}
		if !v.has("compaction completed") {
			t.Error("the program did not compact the conversation")
		}
		eventually(t, 2*time.Minute, "the message that the model did not read got no turn after the compaction", func() bool {
			return v.saw(legionacp.UpdateTurnComplete) == 2 && r.shows(t, message).Read
		})
	}
	if read {
		t.Error("the model read each message before the death or before the compaction, so nobody knows what a compaction does to one that it did not read")
	}
	wantKept("after a compaction")

	r.dies(t)
	v = r.join(t)
	for message, blocks := range sent {
		if r.shows(t, message).ID == "" {
			t.Errorf("a new launcher does not find the message %s", message)
		}
		v.asks(acp.AgentMethodSessionPrompt, message, blocks)()
	}
	wantKept("sent again after a death")
	if turns := v.saw(legionacp.UpdateTurnStarted); turns != 0 {
		t.Errorf("messages that the agent has started %d turns when they came again", turns)
	}
}

// shows asks the reader of the launcher for a message, as sent asks the journal for the IDs that it went under.
func (r *liveRun) shows(t *testing.T, message string) agentrun.Shown {
	t.Helper()
	shown, err := r.seen.Shows(r.opened, r.sent(t, message))
	if err != nil {
		t.Fatal(err)
	}
	return shown
}

func (r *liveRun) sent(t *testing.T, message string) []string {
	t.Helper()
	var kept struct {
		Messages map[string]struct{ Sent []string }
	}
	text, err := os.ReadFile(filepath.Join(r.settings.Journal, "state.json"))
	if err := errors.Join(err, json.Unmarshal(text, &kept)); err != nil || len(kept.Messages[message].Sent) == 0 {
		t.Fatalf("the journal has no ID for the message %s: %v", message, err)
	}
	return kept.Messages[message].Sent
}

// rowsWith reads the program's files without the launcher's code, and gives the rows of messages with one of these IDs.
// Claude Code names several prompts in one row. Other rows have the ID only as the one before them.
func (r *liveRun) rowsWith(t *testing.T, saved string, ids []string) (rows []string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(r.dir, saved))
	if err != nil || len(files) == 0 {
		t.Fatalf("the program has no conversation at %s: %v", saved, err)
	}
	each := strings.Join(ids, "|")
	names := regexp.MustCompile(`"(uuid|source_uuid|client_id)":"(` + each + `)"|"mergedSendUuids":\[[^\]]*"(` + each + `)"`)
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(text)) {
			if names.MatchString(line) {
				rows = append(rows, line[:min(len(line), 200)])
			}
		}
	}
	return rows
}

// liveViewer is a person's client of a live run.
type liveViewer struct{ *viewer }

func (r *liveRun) join(t *testing.T) liveViewer {
	t.Helper()
	v := liveViewer{&viewer{r: r.rig, conn: r.clients.dial(), answers: make(map[string]json.RawMessage), refused: make(map[string]*acp.RequestError)}}
	go v.listen()
	v.call(legionacp.MethodAttach, map[string]any{"_meta": map[string]any{legionacp.KeyAccess: legionacp.AccessWrite, legionacp.KeyActingFor: ana}})()
	return v
}

// asks sends a message, and what it gives waits for the answer.
func (v liveViewer) asks(method, message string, blocks []acp.ContentBlock) func() json.RawMessage {
	params := written(v.viewer, message, "", nil)
	params["prompt"] = blocks
	return v.call(method, params)
}

func (v liveViewer) call(method string, params map[string]any) func() json.RawMessage {
	v.asked++
	id := fmt.Sprint(v.asked)
	v.write(map[string]any{"id": v.asked, "method": method, "params": params})
	return func() (answer json.RawMessage) {
		v.r.t.Helper()
		var refused *acp.RequestError
		eventually(v.r.t, 4*time.Minute, method+" got no answer", func() bool {
			v.mu.Lock()
			defer v.mu.Unlock()
			answer, refused = v.answers[id], v.refused[id]
			return answer != nil || refused != nil
		})
		if refused != nil {
			v.r.t.Logf("%s got the error %v", method, refused)
		}
		return answer
	}
}

func (v liveViewer) saw(kind string) (count int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, each := range v.kinds {
		if each == kind {
			count++
		}
	}
	return count
}

// has says whether the client got this line, as told and stateOf write it.
func (v liveViewer) has(line string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Contains(v.lines, line) || slices.Contains(v.states, line)
}

// firstTurn is the line about the first turn that began since the client joined.
func (v liveViewer) firstTurn() string {
	v.mu.Lock()
	defer v.mu.Unlock()
	if at := slices.IndexFunc(v.lines, func(line string) bool { return strings.HasPrefix(line, "begins ") }); at >= 0 {
		return v.lines[at]
	}
	return ""
}
