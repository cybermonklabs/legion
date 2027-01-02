package agentrun_test

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"golang.org/x/sys/unix"
)

// TestOwnTurnsOnCodex shows that the end of a background job of Codex reaches the agent once, and starts at
// most one turn: the end of a command and of a subagent, while the agent is idle and in a later turn, of a
// command while the model writes its last answer, and of a command after a person stopped the turn that started
// it. Such a stop also ends a subagent, and that starts no turn. The result of a command comes from the
// launcher, and the one of a subagent from Codex, which must run the second version of its subagents for that,
// also with a model that has the first by itself.
//
// When Codex dies, alone or with the launcher, the agent is told once which jobs died with it and which
// results it may not have.
func TestOwnTurnsOnCodex(t *testing.T) {
	install, gateway, token := liveSettings(t, "LEGION_TEST_CODEX_ACP")
	program := liveProgram{
		waits:   "Call exec_command with the cmd `%s` and with yield_time_ms 30000. ",
		writes:  "one call of exec_command with yield_time_ms 30000",
		results: func(t *testing.T, r *rig, _, output string) int { return len(given(t, rowsOf(t, r, r.opened), output)) },
		asked: func(t *testing.T, r *rig) (all []string) {
			for _, row := range rowsOf(t, r, r.opened) {
				if row.Payload.Role == "user" {
					all = append(all, row.text())
				}
			}
			return all
		},
		runs: anyProcess,
	}
	const task = "with exactly the message \"Run the shell command `%s`, wait until it ends, and answer with its output only.\" "
	command := liveJob{"a command", "Call your tool exec_command once, with exactly the cmd `%s` and with yield_time_ms 1000. " +
		"Add nothing to the cmd: no `&`, no nohup, no disown and no redirection. The call returns while the command still " +
		"runs, and that is right. Never look for its output in a file. "}
	subagent := liveJob{"a subagent", "Call your tool spawn_agent once, for a new subagent, with a name that no earlier one has, " + task}
	secondTask := liveJob{"a second task of a subagent", "Call your tool followup_task once, for the subagent that you started last, " + task}
	commands := []liveCase{{command, whileIdle}, {command, inLastAnswer}, {command, inLaterTurn}, {command, afterStop}, {command, afterLateStop}}
	for model, cases := range map[string][]liveCase{
		"gpt-5.4-nano": commands,
		"gpt-6-luna":   slices.Concat(commands, []liveCase{{subagent, whileIdle}, {subagent, inLaterTurn}, {secondTask, inLaterTurn}, {subagent, byStop}, {subagent, afterLateStop}}),
		"gpt-5.6-luna": {{subagent, whileIdle}},
	} {
		t.Run(model, func(t *testing.T) {
			r := liveCodex(t, install, gateway, token, cmp.Or(os.Getenv("LEGION_TEST_MODEL_ROUTE"), "openai")+"/"+model)
			for _, tc := range cases {
				t.Run(tc.job.name+" that ends "+tc.ends, func(t *testing.T) { tc.run(t, program, r.rig, r.seen) })
			}
			if model == "gpt-6-luna" {
				t.Run("the launcher dies while jobs run", func(t *testing.T) {
					r.diesWithTheLauncher(t, program, command, subagent, "command `sleep 300", "subagent ")
				})
				t.Run("Codex dies while a result waits", func(t *testing.T) { r.diesAlone(t, program) })
			}
			for _, thread := range r.seen.threads() {
				if first := rowsOf(t, r.rig, thread)[0].Payload; first.Subagents != "v2" {
					t.Errorf("the subagent %s has the version %q of Codex's subagents, want v2", thread, first.Subagents)
				}
			}
		})
	}
}

// TestOwnTurnsOnClaudeCode shows the same of Claude Code, which itself starts the turn with the end of a
// background job. The launcher adds nothing to the conversation, and tells the daemon of that turn while the
// agent works in it. A stop ends neither a background command nor a background subagent.
//
// After a death, Claude Code only writes into the conversation which jobs ended with it. The launcher's message
// about them starts the turn.
func TestOwnTurnsOnClaudeCode(t *testing.T) {
	install, gateway, token := liveSettings(t, "LEGION_TEST_CLAUDE_ACP")
	program := liveProgram{
		waits:   "Call your tool Bash, not in the background, with exactly the command `%s` and with the timeout 400000. ",
		writes:  "one shell command",
		results: notifications,
		asked:   claudeRows,
		runs:    anyProcess,
	}
	command := liveJob{"a command", "Call your tool Bash once, with exactly the command `%s` and with run_in_background true. "}
	subagent := liveJob{"a subagent", "Call your tool Agent once, with the subagent_type general-purpose, with run_in_background true and " +
		"with exactly the prompt \"Call your tool Bash, not in the background, with exactly the command `%s`, wait until it ends, and " +
		"answer with its output only.\" "}
	r := liveClaude(t, install, gateway, token, "anthropic/claude-haiku-5-5")
	for _, job := range []liveJob{command, subagent} {
		for _, ends := range []string{whileIdle, inLastAnswer, inLaterTurn, afterStop, afterLateStop} {
			t.Run(job.name+" that ends "+ends, func(t *testing.T) { liveCase{job, ends}.run(t, program, r.rig, r.seen) })
		}
	}
	t.Run("a subagent leaves a command running", func(t *testing.T) { r.subagentLeavesACommand(t) })
	t.Run("a stop before the first word takes the message that came into the turn", func(t *testing.T) { r.stopTakesWhatCameIn(t) })
	t.Run("a stop reaches the message that began after the result of its turn", func(t *testing.T) { r.stopReachesALateMessage(t) })
	t.Run("the launcher dies while jobs run", func(t *testing.T) { r.diesWithTheLauncher(t, program, command, subagent) })
	t.Run("the launcher dies after a stop", func(t *testing.T) { r.diesAfterAStop(t, program, command) })
}

func (r *liveRun) subagentLeavesACommand(t *testing.T) {
	kept, file := filepath.Join(r.dir, uuid.NewString()), filepath.Join(r.settings.Directory, uuid.NewString()+".txt")
	gap := longestGap(t, filepath.Join(r.settings.Journal, "state.json"))
	r.liveTurn(t, fmt.Sprintf("Call your tool Agent once, with the subagent_type general-purpose, with run_in_background true and with exactly "+
		"the prompt \"Call your tool Bash once, with exactly the command `sleep 60; tee %s < /proc/sys/kernel/random/uuid` and with "+
		"run_in_background true. The tool answers at once with the ID of the command. Do not wait for the command, call no other tool, "+
		"and end your turn with that ID only. When you hear later that the command ended, read its output, and answer with that output "+
		"only.\" Then end your turn at once. The subagent can give you the ID of its command first: then do nothing, and end your turn. "+
		"When it gives you the output later, which is a UUID, write exactly that output into the file %s with one shell command, and "+
		"then end your turn.", kept, file))
	eventually(t, 50*time.Second, "the journal does not name the command of a subagent that waits", func() bool {
		state, _ := os.ReadFile(filepath.Join(r.settings.Journal, "state.json"))
		return bytes.Contains(state, []byte(" of the subagent ")) && r.daemon.last().Turn == ""
	})
	eventually(t, 4*time.Minute, "the agent did not write the command's output", func() bool {
		got, _ := os.ReadFile(file)
		made, _ := os.ReadFile(kept)
		return len(made) > 0 && strings.Contains(string(got), strings.TrimSpace(string(made)))
	})
	eventually(t, 2*time.Minute, "the turn with the result did not end", func() bool { return r.daemon.last().Turn == "" })
	time.Sleep(15 * time.Second)
	wantNoGap(t, gap)
	wantHeld(t, r.rig)
}

func (r *liveRun) stopTakesWhatCameIn(t *testing.T) {
	eventually(t, 2*time.Minute, "the turn of the case before did not end", func() bool { return r.daemon.last().Turn == "" })
	file := filepath.Join(r.settings.Directory, uuid.NewString()+".txt")
	before, tries := 0, 0
	for ; !r.stopsBeforeTheFirstWord(t, file, &before); tries++ {
		if tries == 9 {
			t.Fatal("the model wrote before the stop each time")
		}
	}
	t.Logf("the model wrote before the stop %d times, and then did not", tries)
	time.Sleep(20 * time.Second)
	r.liveTurn(t, "Call no tool. Say the word FINCH only.")
	eventually(t, time.Minute, "the turn after the stop did not end", func() bool { return len(r.daemon.ends()) >= before+2 })
	time.Sleep(10 * time.Second)
	ends := r.daemon.ends()[before:]
	if len(ends) != 2 || ends[0].Reason != launcherwire.EndReasonStopped || ends[1].Reason != launcherwire.EndReasonCompleted {
		t.Errorf("the turns ended %+v, want the first stopped and the second completed", ends)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the agent carried out the message that the stop took: %v", err)
	}
}

func (r *liveRun) stopReachesALateMessage(t *testing.T) {
	eventually(t, 2*time.Minute, "the turn of the case before did not end", func() bool { return r.daemon.last().Turn == "" })
	v, before, command := r.join(t), len(r.daemon.ends()), fmt.Sprintf("sleep 90.%d", time.Now().UnixNano())
	turn := r.liveTurn(t, "Call no tool. Write all the numbers from 1 to 60, each spelled out in English words on a line of its own.")
	eventually(t, time.Minute, "the model wrote nothing", func() bool { return v.saw("agent_message_chunk") > 0 })
	var got legionacp.SteeringResult
	if err := json.Unmarshal(v.asks(legionacp.MethodSteering, uuid.NewString(), []acp.ContentBlock{acp.TextBlock("Call your tool Bash, not in the background, with exactly the command `" + command + "`.")})(), &got); err != nil || got.Outcome != legionacp.OutcomeInjected {
		t.Fatalf("the message did not go into the turn: %+v, %v", got, err)
	}
	eventually(t, time.Minute, "the agent did not begin the message", func() bool { return runs(command) })
	answer := send(r.rig, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: turn}, launcherwire.DecodeStopAnswer).within(time.Minute)
	wantStop(t, answer, launcherwire.StopOutcomeStopped)
	eventually(t, 10*time.Second, "the command of the stopped message runs on", func() bool { return !runs(command) })
	time.Sleep(20 * time.Second)
	for _, end := range r.daemon.ends()[before:] {
		if end.Reason != launcherwire.EndReasonStopped {
			t.Errorf("after the stop a turn ended %+v, want each one stopped", end)
		}
	}
	if last := r.daemon.last(); last.Turn != "" {
		t.Errorf("after the stop a turn runs: %+v", last)
	}
}

func (r *liveRun) stopsBeforeTheFirstWord(t *testing.T, file string, before *int) bool {
	eventually(t, 2*time.Minute, "the turn before did not end", func() bool { return r.daemon.last().Turn == "" })
	v := r.join(t)
	*before = len(r.daemon.ends())
	turn := r.liveTurn(t, "Call no tool. Write all the numbers from 1 to 300, each spelled out in English words on a line of its own.")
	var got legionacp.SteeringResult
	if err := json.Unmarshal(v.asks(legionacp.MethodSteering, uuid.NewString(), []acp.ContentBlock{acp.TextBlock("Run now exactly the shell command `touch " + file + "`.")})(), &got); err != nil || got.Outcome != legionacp.OutcomeInjected {
		t.Fatalf("the message did not go into the turn: %+v, %v", got, err)
	}
	send(r.rig, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: turn}, launcherwire.DecodeStopAnswer).within(time.Minute)
	return v.saw("agent_message_chunk")+v.saw("agent_thought_chunk") == 0
}

// TestOwnTurnsOnOhMyPi shows the same of Oh My Pi, which also starts the turn with the end of a background job
// itself. After its death it says nothing of the jobs that ran, so the launcher does.
//
// Its shell runs sleep, tee and ls in Oh My Pi's own process, so its rows show which commands run, not the
// process list. The result of a job that ends while the model writes goes into that turn. After a stop, the end of
// a job starts no turn: Oh My Pi keeps the result for the next prompt.
func TestOwnTurnsOnOhMyPi(t *testing.T) {
	program, gateway, token := liveSettings(t, "LEGION_TEST_OMP_ACP")
	command := liveJob{"a command", "Call your tool bash once, with exactly the command `%s` and with async true. "}
	subagent := liveJob{"a subagent", "Call your tool task once, for one subagent, with exactly the task \"Call your tool bash, without async, " +
		"with exactly the command `%s`, wait until it ends, and answer with its output only.\" "}
	r, dsn := liveOhMyPi(t, program, gateway, token, "anthropic/claude-haiku-5-5")
	omp := liveProgram{
		waits:  "Call your tool bash, without async, with exactly the command `%s` and with the timeout 400. ",
		writes: "one shell command",
		results: func(t *testing.T, r *rig, _, output string) int {
			rows := ohMyPiResults(ohMyPiEntries(t, dsn, r.opened), output)
			for _, row := range rows {
				t.Logf("the model got the result in %.600s", row)
			}
			return len(rows)
		},
		asked: func(t *testing.T, r *rig) []string {
			return slices.DeleteFunc(ohMyPiRows(t, dsn, r.opened), func(row string) bool { return !strings.Contains(row, `"role":"user"`) })
		},
		runs:                 func(t *testing.T, text string) bool { return ohMyPiRuns(t, dsn, r.opened, text) },
		resultJoinsTheTurn:   true,
		resultWaitsAfterStop: true,
	}
	for _, job := range []liveJob{command, subagent} {
		for _, ends := range []string{whileIdle, inLastAnswer, inLaterTurn, afterStop, afterLateStop} {
			t.Run(job.name+" that ends "+ends, func(t *testing.T) { liveCase{job, ends}.run(t, omp, r.rig, r.seen) })
		}
	}
	t.Run("the launcher dies while jobs run", func(t *testing.T) { r.diesWithTheLauncher(t, omp, command, subagent) })
}

func liveOhMyPi(t *testing.T, program, gateway, token, model string) (r *liveRun, dsn string) {
	t.Helper()
	dsn, file := testdb.DSNFile(t, "ownturns")
	const models = `{"providers":{"live":{"baseUrl":%q,"api":"anthropic-messages","apiKey":"LEGION_TEST_MODEL_KEY","models":[{"id":%q,"name":"live","reasoning":false,` +
		`"input":["text"],"contextWindow":200000,"maxTokens":16000,"cost":{"input":1,"output":5,"cacheRead":0.1,"cacheWrite":1.25}}]}}}`
	rig := liveRig(t, map[string]string{
		"home/.omp/agent/models.yml": fmt.Sprintf(models, gateway, model),
		"home/.omp/agent/config.yml": fmt.Sprintf(`{"modelRoles":{"default":"live/%s","smol":"live/%[1]s","task":"live/%[1]s"}}`, model),
	}, "LEGION_TEST_MODEL_KEY="+token, ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+file)
	settings := ohmypi.Settings{
		Program:     strings.Fields(program),
		Environment: rig.settings.Environment,
		Directory:   rig.settings.Directory,
		Socket:      rig.settings.Socket,
		RoleText:    filepath.Join(rig.dir, "role.md"),
		Model:       "live/" + model,
	}
	return rig.live(t, func() (agentrun.Program, error) { return ohmypi.Prepare(settings) }), dsn
}

// ohMyPiRows are the rows of a conversation, as Oh My Pi keeps it.
func ohMyPiRows(t *testing.T, dsn, id string) []string {
	t.Helper()
	conn, err := ompsessions.ConnectURL(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	path, found, _, err := ompsessions.FindByID(t.Context(), conn, id)
	if err != nil || !found {
		t.Fatalf("Oh My Pi's conversation %s: %t, %v", id, found, err)
	}
	content, _, err := ompsessions.Read(t.Context(), conn, path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(content), "\n")
}

type ohMyPiEntry struct {
	line       string
	Type       string          `json:"type"`
	CustomType string          `json:"customType"`
	Content    json.RawMessage `json:"content"`
	Data       json.RawMessage `json:"data"`
	Message    struct {
		Role       string          `json:"role"`
		Content    json.RawMessage `json:"content"`
		ToolCallID string          `json:"toolCallId"`
		Details    json.RawMessage `json:"details"`
	} `json:"message"`
}

func ohMyPiEntries(t *testing.T, dsn, id string) []ohMyPiEntry {
	t.Helper()
	var entries []ohMyPiEntry
	for _, row := range ohMyPiRows(t, dsn, id) {
		if strings.TrimSpace(row) == "" {
			continue
		}
		entry := ohMyPiEntry{line: row}
		if err := json.Unmarshal([]byte(row), &entry); err != nil {
			t.Fatalf("a row of Oh My Pi's conversation %s: %v: %.300s", id, err, row)
		}
		entries = append(entries, entry)
	}
	return entries
}

func (e ohMyPiEntry) shown() json.RawMessage {
	switch {
	case e.Type == "custom_message":
		return e.Content
	case e.Type == "message" && e.Message.Role != "assistant":
		return e.Message.Content
	}
	return nil
}

func (e ohMyPiEntry) call() string {
	var data struct {
		ToolCallID string `json:"toolCallId"`
	}
	_ = json.Unmarshal(e.Data, &data)
	return data.ToolCallID
}

func (e ohMyPiEntry) inBackground() bool {
	var details struct {
		Async struct {
			State string `json:"state"`
		} `json:"async"`
	}
	_ = json.Unmarshal(e.Message.Details, &details)
	return details.Async.State == "running"
}

// ohMyPiCalls are the IDs of the tool calls whose arguments hold text.
func ohMyPiCalls(entries []ohMyPiEntry, text string) (calls []string) {
	for _, entry := range entries {
		if entry.Type != "message" || entry.Message.Role != "assistant" {
			continue
		}
		var blocks []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Arguments json.RawMessage `json:"arguments"`
		}
		_ = json.Unmarshal(entry.Message.Content, &blocks)
		for _, block := range blocks {
			if block.Type == "toolCall" && block.ID != "" && textHolds(block.Arguments, text) {
				calls = append(calls, block.ID)
			}
		}
	}
	return calls
}

// ohMyPiResults are the rows that bring output to the model. The result of a call that holds the output itself,
// such as the one that writes it into the file and reads it back, brings nothing: the model had the output before.
func ohMyPiResults(entries []ohMyPiEntry, output string) (rows []string) {
	own := ohMyPiCalls(entries, output)
	for _, entry := range entries {
		if textHolds(entry.shown(), output) && !slices.Contains(own, entry.Message.ToolCallID) {
			rows = append(rows, entry.line)
		}
	}
	return rows
}

func ohMyPiRuns(t *testing.T, dsn, id, text string) bool {
	entries := ohMyPiEntries(t, dsn, id)
	started, ended := map[string]bool{}, map[string]bool{}
	for _, entry := range entries {
		switch {
		case entry.Type == "custom" && entry.CustomType == "tool_execution_start":
			started[entry.call()] = true
		case entry.Type == "custom" && entry.CustomType == "job_result":
			ended[entry.call()] = true
		case entry.Type == "message" && entry.Message.Role == "toolResult" && !entry.inBackground():
			ended[entry.Message.ToolCallID] = true
		}
	}
	return slices.ContainsFunc(ohMyPiCalls(entries, text), func(call string) bool { return started[call] && !ended[call] })
}

// TestTheResultsOfOhMyPi counts the rows of Oh My Pi's conversation that bring a job's output to the model: each
// delivery and each answer to a call that asked for it, but not the answer to the model's own write of it.
func TestTheResultsOfOhMyPi(t *testing.T) {
	const (
		delivered = `{"type":"custom_message","customType":"async-result","content":"Background job sleep-1 has completed: 5c9e"}`
		write     = `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"w","arguments":{"command":"printf 5c9e > f && cat f"}}]}}`
		written   = `{"type":"message","message":{"role":"toolResult","toolCallId":"w","content":[{"type":"text","text":"5c9e"}]}}`
		poll      = `{"type":"message","message":{"role":"assistant","content":[{"type":"toolCall","id":"p","arguments":{"job":"sleep-1"}}]}}`
		polled    = `{"type":"message","message":{"role":"toolResult","toolCallId":"p","content":[{"type":"text","text":"5c9e"}]}}`
		said      = `{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"5c9e"}]}}`
		told      = `{"type":"message","message":{"role":"user","content":[{"type":"text","text":"The job said 5c9e."}]}}`
	)
	for _, tc := range []struct {
		rows []string
		want int
	}{
		{[]string{delivered, write, written, said}, 1},
		{[]string{write, written}, 0},
		{[]string{delivered, poll, polled}, 2},
		{[]string{delivered, delivered}, 2},
		{[]string{told, write, written}, 1},
	} {
		entries := make([]ohMyPiEntry, len(tc.rows))
		for i, row := range tc.rows {
			entries[i].line = row
			if err := json.Unmarshal([]byte(row), &entries[i]); err != nil {
				t.Fatal(err)
			}
		}
		if got := ohMyPiResults(entries, "5c9e"); len(got) != tc.want {
			t.Errorf("the rows %q bring the output %d times, want %d: %q", tc.rows, len(got), tc.want, got)
		}
	}
}

func textHolds(raw json.RawMessage, text string) bool {
	var value any
	if len(raw) == 0 || json.Unmarshal(raw, &value) != nil {
		return false
	}
	var walk func(value any) bool
	walk = func(value any) bool {
		switch value := value.(type) {
		case string:
			return strings.Contains(value, text)
		case []any:
			return slices.ContainsFunc(value, walk)
		case map[string]any:
			return slices.ContainsFunc(slices.Collect(maps.Values(value)), walk)
		}
		return false
	}
	return walk(value)
}

func (r *liveRun) diesWithTheLauncher(t *testing.T, program liveProgram, command, subagent liveJob, named ...string) {
	before := len(r.daemon.ends())
	first, second := "sleep 300."+strconv.Itoa(os.Getpid()), "sleep 301."+strconv.Itoa(os.Getpid())
	r.liveTurn(t, fmt.Sprintf(command.ask, first)+"Then: "+fmt.Sprintf(subagent.ask, second)+
		"Do not wait for either of them, and never start them again. Then end your turn at once.")
	eventually(t, 3*time.Minute, "the turn did not end", func() bool { return len(r.daemon.ends()) > before })
	eventually(t, time.Minute, "the model did not leave both jobs running when its turn ended", func() bool { return program.runs(t, first) && program.runs(t, second) })
	r.dies(t)
	r.tellsOfTheDeath(t, program, before+2, append([]string{"These background jobs of yours still ran then."}, named...)...)
}

func (r *liveRun) diesAfterAStop(t *testing.T, program liveProgram, command liveJob) {
	before, file := len(r.daemon.ends()), filepath.Join(r.settings.Directory, uuid.NewString()+".txt")
	first, held := "sleep 302."+strconv.Itoa(os.Getpid()), "sleep 303."+strconv.Itoa(os.Getpid())
	turn := r.liveTurn(t, fmt.Sprintf(command.ask, first)+"Do not wait for it. Then, before you end this turn: "+fmt.Sprintf(program.waits, held)+
		"When that call has ended, run exactly the shell command `touch "+file+"`.")
	eventually(t, 2*time.Minute, "the model did not start both commands", func() bool { return runs(first) && runs(held) })
	send(r.rig, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: turn}, launcherwire.DecodeStopAnswer).within(time.Minute)
	eventually(t, time.Minute, "the stopped turn did not end", func() bool { return len(r.daemon.ends()) > before })
	const word = "These background jobs of yours still ran then."
	told := func() []string {
		return slices.DeleteFunc(program.asked(t, r.rig), func(text string) bool { return !strings.Contains(text, word) })
	}
	earlier := len(told())
	r.dies(t)
	time.Sleep(20 * time.Second)
	if turn := r.daemon.last().Turn; len(told()) != earlier || turn != "" {
		t.Errorf("a person stopped the work, and after the restart the agent was told %q, and the turn %q runs", told()[earlier:], turn)
	}
	const next = "Say what became of your background job, in one sentence."
	asked := func() int {
		return len(slices.DeleteFunc(program.asked(t, r.rig), func(text string) bool { return !strings.Contains(text, asksStart) }))
	}
	ends, questions := len(r.daemon.ends()), asked()
	r.liveTurn(t, next)
	eventually(t, time.Minute, "the next message got no turn", func() bool { return len(r.daemon.ends()) > ends && r.daemon.last().Turn == "" })
	time.Sleep(15 * time.Second)
	eventually(t, time.Minute, "a turn still runs", func() bool { return r.daemon.last().Turn == "" })
	turns := len(r.daemon.ends()) - ends - (asked() - questions)
	if got := told()[earlier:]; len(got) != 1 || !strings.Contains(got[0], next) || turns != 1 {
		t.Errorf("the agent was told %q in %d turns, not counting a question of the launcher about the task that this agent "+
			"cannot start, want its jobs once, before the next message", got, turns)
	}
	wantHeld(t, r.rig)
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the agent went on with the stopped work: %v", err)
	}
}

func (r *liveRun) diesAlone(t *testing.T, program liveProgram) {
	before, known := len(r.daemon.ends()), len(r.seen.threads())
	held := "sleep 24." + strconv.Itoa(os.Getpid())
	r.liveTurn(t, "Call your tool spawn_agent once, for a new subagent, with a name that no earlier one has, with exactly the message "+
		"\"Answer with the word READY only.\" Do not wait for it, and never start it again. Then call your tool exec_command with the cmd "+
		"`"+held+"` and with yield_time_ms 30000.")
	eventually(t, 2*time.Minute, "the model did not start `"+held+"`, or its subagent did not end before that", func() bool {
		return runs(held) && len(r.seen.threads()) > known && !r.seen.subagent()
	})
	if err := exec.Command("pkill", "-KILL", "-P", strconv.Itoa(r.host.processes[len(r.host.processes)-1].cmd.Process.Pid)).Run(); err != nil {
		t.Fatalf("kill Codex below its adapter: %v", err)
	}
	r.tellsOfTheDeath(t, program, before+2, "These background jobs of yours had ended before", "subagent ", "command `"+held+"`")
}

func (r *liveRun) tellsOfTheDeath(t *testing.T, program liveProgram, ends int, parts ...string) {
	t.Helper()
	told := func() []string {
		return slices.DeleteFunc(program.asked(t, r.rig), func(text string) bool { return !strings.Contains(text, parts[0]) })
	}
	eventually(t, 3*time.Minute, "the turn after the death did not end", func() bool {
		return len(r.daemon.ends()) >= ends && r.daemon.last().Turn == "" && len(told()) > 0
	})
	time.Sleep(15 * time.Second)
	t.Logf("the agent was told %q", told())
	if turn := r.daemon.last().Turn; len(told()) != 1 || turn != "" {
		t.Errorf("the agent was told %d times of the death, and the turn %q runs, want once and none", len(told()), turn)
	} else if slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(told()[0], part) }) {
		t.Errorf("the agent was told %q, want all of %q in it", told()[0], parts)
	}
	wantHeld(t, r.rig)
}

type liveProgram struct {
	waits                string
	writes               string
	results              func(t *testing.T, r *rig, command, output string) int
	asked                func(t *testing.T, r *rig) []string
	runs                 func(t *testing.T, text string) bool
	resultJoinsTheTurn   bool
	resultWaitsAfterStop bool
}

func anyProcess(_ *testing.T, text string) bool { return runs(text) }

const (
	whileIdle     = "while the agent is idle"
	inLastAnswer  = "while the model writes its last answer"
	inLaterTurn   = "in a later turn"
	afterStop     = "after a stop"
	afterLateStop = "after a stop that finds no turn"
	byStop        = "by a stop"
)

type liveJob struct{ name, ask string }

type liveCase struct {
	job  liveJob
	ends string
}

func (tc liveCase) run(t *testing.T, program liveProgram, r *rig, seen *recorder) {
	free := func() bool { return r.daemon.last().Turn == "" }
	eventually(t, 2*time.Minute, "the turn of the case before did not end", free)
	before := len(r.daemon.ends())
	gap := longestGap(t, filepath.Join(r.settings.Journal, "state.json"))
	kept, file := filepath.Join(r.dir, uuid.NewString()), filepath.Join(r.settings.Directory, uuid.NewString()+".txt")
	seconds, then := "25", "Now end your turn at once, with no other tool call in this turn: do not wait for the command, and do not look at it again."
	if tc.ends == inLastAnswer {
		seconds, then = "6", "After that one call, call no other tool in this turn: answer this message at once with a text, all the numbers from 1 to 600, each spelled out in English words on a line of its own. Leave none out, and say nothing about the command. This holds for this turn only: when the output reaches you later, write it into the file as I asked."
	}
	command := "sleep " + seconds + "; tee " + kept + " < /proc/sys/kernel/random/uuid"
	over := func() bool { return len(r.daemon.ends()) > before }
	ask := fmt.Sprintf(tc.job.ask+"Do not wait for it, and do not ask for its output. When its output reaches you later, "+
		"write exactly that output into the file %s with %s, and then end your turn. ", command, file, program.writes)
	stop := func(turn string) launcherwire.StopAnswer {
		return send(r, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: turn}, launcherwire.DecodeStopAnswer).within(time.Minute)
	}
	if tc.ends == afterStop || tc.ends == byStop {
		held := "sleep 300; ls " + file
		turn := r.liveTurn(t, ask+"Now, right after that one call and before you end this turn: "+fmt.Sprintf(program.waits, held)+
			"I will stop that call.")
		eventually(t, time.Minute, "the model did not start the job and `sleep 300`", func() bool { return program.runs(t, kept) && program.runs(t, held) })
		t.Logf("the stop: %+v", stop(turn))
	} else {
		r.liveTurn(t, ask+then)
		if tc.ends == inLastAnswer {
			eventually(t, 2*time.Minute, "the model did not start the job", func() bool { _, err := os.Stat(kept); return err == nil || over() })
			if over() {
				t.Fatal("the model did not write until the job ended")
			}
		}
		eventually(t, 3*time.Minute, "the turn did not end", over)
	}
	turns, copies, quiet := 1, 0, 40*time.Second
	if tc.ends != byStop {
		turns, copies, quiet = 2, 1, 15*time.Second
		if tc.ends == inLastAnswer && program.resultJoinsTheTurn {
			turns = 1
		}
		if tc.ends != inLastAnswer {
			if _, err := os.Stat(kept); err == nil {
				t.Fatal("the model did not end its turn before the job ended")
			}
			eventually(t, 30*time.Second, "the model did not leave the job running when its turn ended", func() bool { return program.runs(t, kept) })
		}
		switch tc.ends {
		case inLaterTurn:
			r.liveTurn(t, fmt.Sprintf(program.waits, "sleep 25")+"When it has ended, make the same call once more. As soon as the "+
				"output of the job from before reaches you, write it into its file as I asked. End your turn when both calls have ended.")
		case afterLateStop:
			if answer, ok := stop(r.daemon.ends()[before].Turn).(launcherwire.StopResult); !ok || answer.State != launcherwire.StopOutcomeNothing {
				t.Errorf("the stop of a turn that is over got the answer %+v", answer)
			}
		case afterStop:
			if program.resultWaitsAfterStop {
				// After a person's stop nothing starts by itself: the end of the job starts no turn, and its result
				// comes with the next prompt.
				eventually(t, 2*time.Minute, "the job did not end", func() bool { made, _ := os.ReadFile(kept); return len(made) > 0 })
				time.Sleep(time.Minute)
				if ended := len(r.daemon.ends()) - before; ended != 1 || !free() {
					t.Fatalf("after the stop, the end of the job started a turn: %d turns ended, and the turn %q runs", ended, r.daemon.last().Turn)
				}
				made, _ := os.ReadFile(kept)
				if got := program.results(t, r, command, strings.TrimSpace(string(made))); got != 1 {
					t.Fatalf("before the next prompt, the conversation has the job's result %d times, want 1", got)
				}
				r.liveTurn(t, "Do now what is left of the work that I gave you before, and then end your turn.")
			}
		}
		eventually(t, 4*time.Minute, "the agent did not write the job's output", func() bool {
			if tc.ends == afterStop && !program.resultWaitsAfterStop {
				return len(r.daemon.ends()) > before+1
			}
			got, _ := os.ReadFile(file)
			made, _ := os.ReadFile(kept)
			return len(made) > 0 && strings.Contains(string(got), strings.TrimSpace(string(made)))
		})
		eventually(t, 2*time.Minute, "the turn with the result did not end", free)
	}
	time.Sleep(quiet)
	eventually(t, 2*time.Minute, "a second turn did not end", free)
	if tc.ends == afterStop && program.resultWaitsAfterStop {
		longest, reads, err := gap()
		t.Logf("the longest time in which the journal had neither a turn nor a job: %s, while the agent waited for the next prompt (%d reads, %v)", longest, reads, err)
	} else {
		wantNoGap(t, gap)
	}
	ends := r.daemon.ends()[before:]
	for _, end := range ends {
		t.Logf("the turn %s: %s", end.Turn, end.Reason)
		if !slices.ContainsFunc(r.daemon.all(), func(state agentrun.State) bool { return state.Turn == end.Turn }) {
			t.Errorf("the daemon did not see that the turn %s ran", end.Turn)
		}
	}
	if len(ends) != turns {
		t.Errorf("%d turns, want %d: the one that started the job, and one more if the job ended by itself", len(ends), turns)
	}
	made, err := os.ReadFile(kept)
	if (err == nil) != (tc.ends != byStop) {
		t.Errorf("the job ended %s, and its output: %q, %v", tc.ends, made, err)
	}
	if got := program.results(t, r, command, strings.TrimSpace(string(made))); got != copies {
		t.Errorf("the model got the result %d times, want %d", got, copies)
	}
	if tc.ends == byStop {
		if seen.subagent() {
			t.Error("the updates, which each client gets, still show the subagent as running")
		}
		rows := rowsOf(t, r, r.opened)
		r.liveTurn(t, "Call no tool. Does the subagent that you started last still run? Answer with the word RUNS or the word ENDED only.")
		eventually(t, time.Minute, "the turn with the question did not end", func() bool { return len(r.daemon.ends()) > before+turns })
		ended := false
		for _, row := range rowsOf(t, r, r.opened)[len(rows):] {
			if row.Payload.Role != "" {
				t.Logf("after the stop, %s: %s", row.Payload.Role, row.text())
			}
			ended = ended || row.Payload.Role == "assistant" && strings.Contains(row.text(), `"ENDED"`)
		}
		if !ended {
			t.Error("the model does not say that the subagent, which the stop ended, has ended")
		}
	}
}

func runs(text string) bool {
	commands, _ := filepath.Glob("/proc/[0-9]*/cmdline")
	return slices.ContainsFunc(commands, func(path string) bool {
		command, _ := os.ReadFile(path)
		return strings.Contains(strings.ReplaceAll(string(command), "\x00", " "), text)
	})
}

func claudeRows(t *testing.T, r *rig) []string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(r.dir, "claude/projects/*", r.opened+".jsonl"))
	if err != nil || len(found) != 1 {
		t.Fatalf("Claude Code's file of the conversation %s: %v, %v", r.opened, found, err)
	}
	raw, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(strings.Split(string(raw), "\n"), func(line string) bool {
		var row struct {
			ID string `json:"uuid"`
		}
		return json.Unmarshal([]byte(line), &row) != nil || row.ID == ""
	})
}

func notifications(t *testing.T, r *rig, command, _ string) int {
	t.Helper()
	told, calls := 0, make(map[string]bool)
	for _, line := range claudeRows(t, r) {
		var row struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal([]byte(line), &row) != nil {
			continue
		}
		var blocks []struct {
			Type  string          `json:"type"`
			ID    string          `json:"id"`
			Input json.RawMessage `json:"input"`
		}
		_ = json.Unmarshal(row.Message.Content, &blocks)
		for _, block := range blocks {
			if block.Type == "tool_use" && strings.Contains(string(block.Input), command) {
				calls[block.ID] = true
			}
		}
		for call := range calls {
			if strings.Contains(line, "<tool-use-id>"+call+"</tool-use-id>") {
				t.Logf("the model was told in a row %s", row.Type)
				told++
			}
		}
	}
	return told
}

type codexRow struct {
	Type    string `json:"type"`
	Payload struct {
		Type      string          `json:"type"`
		Role      string          `json:"role"`
		Call      string          `json:"call_id"`
		Name      string          `json:"name"`
		Input     string          `json:"input"`
		Content   json.RawMessage `json:"content"`
		Output    json.RawMessage `json:"output"`
		Subagents string          `json:"multi_agent_version"`
	} `json:"payload"`
}

func (row codexRow) text() string { return string(row.Payload.Content) + string(row.Payload.Output) }

func rowsOf(t *testing.T, r *rig, thread string) []codexRow {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(r.dir, "codex/sessions/*/*/*/rollout-*-"+thread+".jsonl"))
	if err != nil || len(found) != 1 {
		t.Fatalf("Codex's file of the thread %s: %v, %v", thread, found, err)
	}
	raw, err := os.ReadFile(found[0])
	if err != nil {
		t.Fatal(err)
	}
	var rows []codexRow
	for line := range strings.Lines(string(raw)) {
		var row codexRow
		if json.Unmarshal([]byte(line), &row) == nil {
			rows = append(rows, row)
		}
	}
	return rows
}

func given(t *testing.T, rows []codexRow, output string) []codexRow {
	t.Helper()
	if output == "" {
		return nil
	}
	waits := make(map[string]bool)
	var got []codexRow
	for _, row := range rows {
		p := row.Payload
		for _, tool := range []string{"wait_agent", "list_agents", "write_stdin"} {
			waits[p.Call] = waits[p.Call] || strings.Contains(p.Name+p.Input, tool)
		}
		if row.Type == "response_item" && strings.Contains(row.text(), output) &&
			(p.Role == "user" || p.Type == "agent_message" || p.Call != "" && waits[p.Call]) {
			t.Logf("the model got the result in %+v", row)
			got = append(got, row)
		}
	}
	return got
}

func longestGap(t *testing.T, file string) func() (time.Duration, int, error) {
	t.Helper()
	over, ended := make(chan struct{}), make(chan struct{})
	stop := sync.OnceFunc(func() { close(over) })
	t.Cleanup(stop)
	var most time.Duration
	var failed error
	reads := 0
	go func() {
		defer close(ended)
		var last time.Time
		missed := false
		for {
			select {
			case <-over:
				return
			case <-time.After(3 * time.Millisecond):
			}
			var kept struct {
				Open *struct{} `json:"open"`
				Held []any     `json:"held"`
			}
			at := time.Now()
			data, err := os.ReadFile(file)
			if err := cmp.Or(err, json.Unmarshal(data, &kept)); err != nil {
				failed = err
				continue
			}
			if kept.Open == nil && len(kept.Held) == 0 {
				missed = true
				continue
			}
			if missed && !last.IsZero() {
				most = max(most, at.Sub(last))
			}
			last, missed = at, false
			reads++
		}
	}()
	return func() (time.Duration, int, error) {
		stop()
		<-ended
		return most, reads, failed
	}
}

func liveSettings(t *testing.T, adapter string) (install, gateway, token string) {
	t.Helper()
	install, gateway = os.Getenv(adapter), strings.TrimSuffix(os.Getenv("LEGION_TEST_MODEL_URL"), "/")
	file := os.Getenv("LEGION_TEST_MODEL_TOKEN_FILE")
	if install == "" || gateway == "" || file == "" {
		t.Skipf("%s, LEGION_TEST_MODEL_URL and LEGION_TEST_MODEL_TOKEN_FILE name no adapter and no model", adapter)
	}
	text, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return install, gateway, strings.TrimSpace(string(text))
}

func liveAdapter(t *testing.T, install, name string) []string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	return []string{node, filepath.Join(install, "node_modules/@agentclientprotocol", name, "dist/index.js")}
}

func eventually(t *testing.T, wait time.Duration, not string, holds func() bool) {
	t.Helper()
	for deadline := time.Now().Add(wait); !holds(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s in %s", not, wait)
		}
	}
}

type liveRun struct {
	*rig
	prepare func() (agentrun.Program, error)
	seen    *recorder
	host    *liveHost
	said    *timeline
}

func liveCodex(t *testing.T, install, gateway, token, model string) *liveRun {
	t.Helper()
	program := cmp.Or(os.Getenv("LEGION_TEST_CODEX"), filepath.Join(install, "node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"))
	version, err := exec.Command(program, "--version").Output()
	if err != nil {
		t.Fatalf("ask %s for its version: %v", program, err)
	}
	t.Logf("the program: %s", strings.TrimSpace(string(version)))
	config := strings.Join([]string{
		`model_provider = "gateway"`,
		`model_reasoning_effort = "low"`,
		`check_for_update_on_startup = false`,
		`[features]`,
		`shell_snapshot = false`,
		`[model_providers.gateway]`,
		`name = "gateway"`,
		`base_url = "` + gateway + `/v1"`,
		`wire_api = "responses"`,
		`env_key = "LEGION_TEST_MODEL_KEY"`,
	}, "\n")
	r := liveRig(t, map[string]string{"codex/config.toml": config}, "LEGION_TEST_MODEL_KEY="+token)
	settings := codex.Settings{
		Adapter:     liveAdapter(t, install, "codex-acp"),
		Codex:       program,
		Environment: r.settings.Environment,
		Directory:   r.settings.Directory,
		Home:        filepath.Join(r.dir, "codex"),
		Socket:      r.settings.Socket,
		RoleText:    filepath.Join(r.dir, "role.md"),
		Model:       model,
	}
	return r.live(t, func() (agentrun.Program, error) { return codex.Prepare(settings) })
}

// liveClaude starts the launcher's runner with Claude Code behind its adapter. With a timeline, the run writes into it
// each message of the program and what the gate said before it, and the adapter passes on more of Claude Code's own
// messages for that record.
func liveClaude(t *testing.T, install, gateway, token, model string, said ...*timeline) *liveRun {
	t.Helper()
	environment := []string{"ANTHROPIC_BASE_URL=" + gateway, "ANTHROPIC_API_KEY=" + token, "DISABLE_TELEMETRY=1", "DISABLE_ERROR_REPORTING=1",
		"DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1"}
	for _, name := range []string{"ANTHROPIC_MODEL", "ANTHROPIC_DEFAULT_HAIKU_MODEL", "ANTHROPIC_DEFAULT_SONNET_MODEL",
		"ANTHROPIC_DEFAULT_OPUS_MODEL", "ANTHROPIC_SMALL_FAST_MODEL", "CLAUDE_CODE_SUBAGENT_MODEL"} {
		environment = append(environment, name+"="+model)
	}
	r := liveRig(t, map[string]string{"claude/settings.json": "{}", "tmp/empty": ""}, environment...)
	settings := claudecode.Settings{
		Adapter:     liveAdapter(t, install, "claude-agent-acp"),
		Claude:      cmp.Or(os.Getenv("LEGION_TEST_CLAUDE"), filepath.Join(install, "node_modules/@anthropic-ai/claude-agent-sdk-linux-x64/claude")),
		Environment: r.settings.Environment,
		Directory:   r.settings.Directory,
		ConfigDir:   filepath.Join(r.dir, "claude"),
		Temporary:   filepath.Join(r.dir, "tmp"),
		Socket:      r.settings.Socket,
		RoleText:    filepath.Join(r.dir, "role.md"),
		Model:       model,
	}
	return r.live(t, func() (agentrun.Program, error) { return claudecode.Prepare(settings) }, said...)
}

func liveRig(t *testing.T, files map[string]string, environment ...string) *rig {
	t.Helper()
	dir, err := os.MkdirTemp("", "own-turns-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the run's directory: %s", dir)
	files["role.md"], files["work/.keep"], files["home/.keep"] = "You are the implementer.", "", ""
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	return &rig{t: t, dir: dir, daemon: &daemon{}, settings: agentrun.Settings{
		Agent:          agentrun.Agent{Issue: "LEG-7", Role: "leg-7-implementer"},
		Run:            "live",
		Directory:      filepath.Join(dir, "work"),
		Environment:    append(environment, "PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8", "HOME="+filepath.Join(dir, "home")),
		SkillInstaller: "/bin/true",
		RoleType:       "implementer",
		NewTries:       1,
		Socket:         filepath.Join(dir, "agent.sock"),
		Clients:        filepath.Join(dir, "acp.sock"),
		Journal:        filepath.Join(dir, "journal"),
		Saved:          filepath.Join(dir, "saved"),
		Log:            slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelInfo})),
	}}
}

func (r *rig) live(t *testing.T, prepare func() (agentrun.Program, error), said ...*timeline) *liveRun {
	t.Helper()
	run := &liveRun{rig: r, prepare: prepare}
	if len(said) > 0 {
		run.said = said[0]
	}
	run.open(t)
	t.Cleanup(func() {
		run.close(t)
		if err := clearRun(r.dir); err != nil {
			t.Errorf("the run's directory %s is not cleared: %v", r.dir, err)
		}
	})
	return run
}

func (r *liveRun) open(t *testing.T) {
	t.Helper()
	program, err := r.prepare()
	if err != nil {
		t.Fatal(err)
	}
	updates, err := os.OpenFile(filepath.Join(r.dir, "updates.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	r.seen = &recorder{Program: program, updates: updates, subagents: make(map[acp.SessionId]bool),
		said: r.said, orders: r.daemon.orders}
	r.host = &liveHost{errors: r.settings.Log}
	if r.said != nil {
		r.host.rewrite = r.said.rewrite
	}
	r.settings.Conversation = r.opened
	ctx, stop := context.WithCancel(context.Background())
	listener, clients := &pipes{open: make(chan net.Conn), closed: make(chan struct{})}, &pipes{open: make(chan net.Conn), closed: make(chan struct{})}
	ended := make(chan error, 1)
	r.listener, r.clients, r.ended, r.stop = listener, clients, ended, stop
	settings, seen, host, known := r.settings, r.seen, r.host, len(r.daemon.all())
	go func() {
		ended <- agentrun.RunOn(ctx, settings, seen, host, r.daemon, r.daemon, listener, clients, time.Now)
	}()
	eventually(t, 2*time.Minute, "the conversation did not open", func() bool {
		select {
		case err := <-ended:
			ended <- err
			t.Fatalf("the runner ended before the conversation opened: %v", err)
		default:
		}
		return len(r.daemon.all()) > known && r.daemon.last().Conversation != ""
	})
	r.opened = r.daemon.last().Conversation
}

func (r *liveRun) close(t *testing.T) {
	t.Helper()
	r.host.end()
	r.stop()
	select {
	case err := <-r.ended:
		t.Logf("the runner ended: %v", err)
	case <-time.After(time.Minute):
		t.Error("the runner did not end in a minute")
	}
}

// dies kills the program and starts it again, as after a death of the launcher. Each of whileDead runs after the
// kill, when the host has ended all that the program left, and before the new start.
func (r *liveRun) dies(t *testing.T, whileDead ...func()) {
	t.Helper()
	died := r.settings.Journal + ".died"
	if err := os.CopyFS(died, os.DirFS(r.settings.Journal)); err != nil {
		t.Fatal(err)
	}
	told := r.daemon.ends()
	r.close(t)
	for _, look := range whileDead {
		look()
	}
	r.daemon.set(func(d *daemon) { d.got = told })
	if err := errors.Join(os.RemoveAll(r.settings.Journal), os.Rename(died, r.settings.Journal)); err != nil {
		t.Fatal(err)
	}
	r.open(t)
}

func clearRun(dir string) error {
	stays := []string{"claude", "claude/projects", "codex", "codex/sessions", "journal", "role.md", "updates.jsonl"}
	var failed []error
	for _, pattern := range []string{"*", "claude/*", "codex/*"} {
		found, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, path := range found {
			if name, err := filepath.Rel(dir, path); err != nil || !slices.Contains(stays, name) {
				failed = append(failed, err, os.RemoveAll(path))
			}
		}
	}
	return errors.Join(failed...)
}

func (r *rig) liveTurn(t *testing.T, text string) string {
	t.Helper()
	answer := send(r, launcherwire.TurnRequest{ID: uuid.NewString(), Conversation: r.opened, Message: uuid.NewString(),
		Blocks: []acp.ContentBlock{acp.TextBlock(text)}}, launcherwire.DecodeTurnAnswer).within(2 * time.Minute)
	started, ok := answer.(launcherwire.TurnStarted)
	if !ok {
		t.Fatalf("the turn got the answer %+v, want started", answer)
	}
	return started.Turn
}

func wantNoGap(t *testing.T, gap func() (time.Duration, int, error)) {
	t.Helper()
	if longest, reads, err := gap(); err != nil || reads == 0 {
		t.Errorf("nobody can say whether the journal always had a turn or a job: %d reads had one, and one failed: %v", reads, err)
	} else if longest > 100*time.Millisecond {
		t.Errorf("for %s the journal had neither a turn nor a job, and then a turn with the result came", longest)
	} else {
		t.Logf("the longest time in which the journal had neither a turn nor a job before the last turn: %s, in %d reads", longest, reads)
	}
}

type recorder struct {
	agentrun.Program
	updates *os.File
	said    *timeline
	orders  func() agentrun.Orders

	mu        sync.Mutex
	subagents map[acp.SessionId]bool
}

func (p *recorder) Extension(method string, params json.RawMessage) agentrun.Signal {
	if p.said != nil {
		p.said.heard(p.orders(), method, params)
	}
	if bytes.Contains(params, []byte("background_tasks_changed")) {
		_, _ = fmt.Fprintf(p.updates, "{\"at\":%q,\"list\":%s}\n", time.Now().Format(time.RFC3339Nano), params)
	}
	return p.Program.Extension(method, params)
}

func (p *recorder) Update(update acpclient.Update) agentrun.Signal {
	if p.said != nil {
		p.said.updated(p.orders(), update)
	}
	signal := p.Program.Update(update)
	var ended []string
	for _, job := range signal.Ended {
		ended = append(ended, job.ID+" "+job.Name)
	}
	row, err := json.Marshal(struct {
		At     time.Time       `json:"at"`
		Params json.RawMessage `json:"params"`
		Ended  []string        `json:"ended,omitempty"`
	}{time.Now(), update.Raw, ended})
	if err == nil {
		_, _ = p.updates.Write(append(row, '\n'))
	}
	var line struct {
		Update struct {
			Session acp.SessionId `json:"sessionId"`
			State   *struct {
				State string `json:"state"`
			} `json:"state"`
		} `json:"update"`
	}
	if update.Kind == "subagent_update" && json.Unmarshal(update.Raw, &line) == nil && line.Update.State != nil && !p.Nested(update) {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.subagents[line.Update.Session] = line.Update.State.State == "running"
	}
	return signal
}

func (p *recorder) subagent() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(slices.Collect(maps.Values(p.subagents)), true)
}

func (p *recorder) threads() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var all []string
	for session := range p.subagents {
		all = append(all, string(session[strings.LastIndexByte(string(session), ':')+1:]))
	}
	return all
}

type liveHost struct {
	errors    *slog.Logger
	processes []*liveProcess
	rewrite   func(line []byte) []byte
}

// Start starts the adapter in a group of its own. The test is the child subreaper of what it starts, as the
// launcher is (launcher.adoptOrphans), so a process that the program leaves, also in a session of its own, comes
// to the test when its parent dies, and End can end it. Wait waits at most waitDelay for the adapter's stderr once
// the adapter has exited, since a process that it left can hold that pipe open.
func (h *liveHost) Start(_ context.Context, command agentrun.Command) (agentrun.Process, error) {
	if err := subreaper(); err != nil {
		return nil, fmt.Errorf("make the test the child subreaper of what it starts: %w", err)
	}
	cmd := exec.Command(command.Argv[0], command.Argv[1:]...)
	cmd.Env, cmd.Dir = command.Environment, command.Directory
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr, cmd.WaitDelay = logWriter{h.errors}, waitDelay
	inRead, inWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdin, cmd.Stdout = inRead, outWrite
	var known []int
	for _, c := range children() {
		known = append(known, c.pid)
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	_, _ = inRead.Close(), outWrite.Close()
	leader, _, _ := statOf(cmd.Process.Pid)
	p := &liveProcess{cmd: cmd, in: inWrite, to: inWrite, out: outRead, exited: make(chan struct{}), leader: leader.start, known: known}
	if h.rewrite != nil {
		p.to = &lineWriter{to: inWrite, rewrite: h.rewrite}
	}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	h.processes = append(h.processes, p)
	return p, nil
}

// waitDelay is how long Wait waits for the adapter's stderr after the adapter has exited.
const waitDelay = 5 * time.Second

// child is a child of the test: its process ID, its process group, its state (Z when it has died and nobody has taken
// it away yet), and its start in clock ticks since the boot.
type child struct {
	pid, group   int
	state, start string
}

// children gives the processes whose parent is the test, as the kernel names each one's parent in its stat. The
// kernel has no other list of them; the launcher reads its own processes in the same way (roleDescendants).
func children() (found []child) {
	self := os.Getpid()
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		if c, parent, ok := statOf(pid); ok && parent == self {
			found = append(found, c)
		}
	}
	return found
}

// statOf reads the process group, the state, the start and the parent of a process from its stat.
func statOf(pid int) (c child, parent int, ok bool) {
	stat, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return child{}, 0, false
	}
	// The name of the command comes in parentheses and can hold any byte, so the fields begin after the last one:
	// the state, the parent, the group, and the start as the 20th.
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 20 {
		return child{}, 0, false
	}
	parent, err1 := strconv.Atoi(fields[1])
	group, err2 := strconv.Atoi(fields[2])
	if err1 != nil || err2 != nil {
		return child{}, 0, false
	}
	return child{pid: pid, group: group, state: fields[0], start: fields[19]}, parent, true
}

func (*liveHost) Run(context.Context, agentrun.Command) error { return nil }

// end ends each program of the host, and gives up after a minute, so that a test that ends the host goes on to its
// own checks.
func (h *liveHost) end() {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, p := range h.processes {
		_ = p.End(ctx)
	}
}

type liveProcess struct {
	cmd     *exec.Cmd
	in, out *os.File
	to      io.Writer
	exited  chan struct{}
	err     error
	// leader is the start of the program, which tells it from a process that takes its number later.
	leader string
	// known are the children that the test had before the program started.
	known []int
	// sweep holds one end of what the program left at a time, and swept says that one found nothing left.
	sweep sync.Mutex
	swept bool
}

func (p *liveProcess) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *liveProcess) Write(b []byte) (int, error) { return p.to.Write(b) }
func (p *liveProcess) Close() error                { return errors.Join(p.in.Close(), p.out.Close()) }

func (p *liveProcess) Wait() error {
	<-p.exited
	return p.err
}

func (p *liveProcess) Tree() (journal.ProcessTree, error) { return journal.ProcessTree{}, nil }

// End ends the program's group, and then all that the program left, as the launcher ends every process of a run
// before the next start (agentProcess.End). It signals the group only while the program is still the test's child,
// alive or dead and not yet taken away, since the number of a group whose leader is gone can go to another one. Go
// takes the program away before it has read the last of the program's output (cmd.WaitDelay), so exited does not
// tell that. A second End, as the runner and the test can both give, waits for the first, and it looks again only
// when the first did not finish: after the program has ended, a new child of the test is a new program's, not a
// leftover of this one.
func (p *liveProcess) End(ctx context.Context) error {
	pid := p.cmd.Process.Pid
	if now, parent, ok := statOf(pid); ok && parent == os.Getpid() && now.start == p.leader {
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	select {
	case <-p.exited:
	case <-ctx.Done():
		return ctx.Err()
	}
	p.sweep.Lock()
	defer p.sweep.Unlock()
	if p.swept {
		return nil
	}
	err := p.endLeft(ctx)
	p.swept = err == nil
	return err
}

// endLeft kills what the program left, which the kernel gave to the test as the child subreaper: each child of the
// test outside the test's own process group, which keeps each command that the test starts itself (the program has
// a group of its own), that is not the program and that the test did not have before the program started. A process
// that it kills can leave children of its own, which come to the test too, so it goes on until a look finds none. It
// reads each process again just before the signal, and signals it and takes it away only when it is the same one.
// Only the test can take a child of its own away, so no number of one can go to another process meanwhile.
func (p *liveProcess) endLeft(ctx context.Context) error {
	own := syscall.Getpgrp()
	for {
		left := slices.DeleteFunc(children(), func(c child) bool {
			return c.pid == p.cmd.Process.Pid || c.group == own || slices.Contains(p.known, c.pid)
		})
		if len(left) == 0 {
			return nil
		}
		for _, c := range left {
			if now, parent, ok := statOf(c.pid); !ok || parent != os.Getpid() || now.start != c.start {
				continue
			}
			_ = syscall.Kill(c.pid, syscall.SIGKILL)
			if err := reap(ctx, c.pid); err != nil {
				return err
			}
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// reap takes away a child that the test has killed. It gives up at the end of ctx, since a child can stay in the
// kernel for a long time after the signal, as in a read of a disk that does not answer.
func reap(ctx context.Context, pid int) error {
	for {
		var status unix.WaitStatus
		if got, err := unix.Wait4(pid, &status, unix.WNOHANG, nil); got == pid || err != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// lineWriter gives the program each line that the runner writes after rewrite changed it.
type lineWriter struct {
	mu      sync.Mutex
	to      io.Writer
	rewrite func(line []byte) []byte
	held    []byte
}

func (w *lineWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.held = append(w.held, b...)
	for {
		end := bytes.IndexByte(w.held, '\n')
		if end < 0 {
			return len(b), nil
		}
		if _, err := w.to.Write(w.rewrite(w.held[:end+1])); err != nil {
			return 0, err
		}
		w.held = w.held[end+1:]
	}
}

type logWriter struct{ log *slog.Logger }

func (w logWriter) Write(b []byte) (int, error) {
	w.log.Info("the program wrote", "text", strings.TrimSpace(string(b)))
	return len(b), nil
}

// TestAClaudeCodeConversationGoesFromTheAdapterToTheWorkerShimAndBack runs the pinned Claude Code behind its
// adapter, then as the worker shim starts it, then behind the adapter again, on one conversation, against a
// stand-in for the model. `claude --resume` finds the conversation that the adapter wrote at the path that
// claudelaunch.TranscriptPath names, with its last turn; with that file put aside, the model gets no copy of the
// turn. The adapter opens again the conversation that the worker shim went on with. Each launch sends the model
// the role text that it was given. As a control, a conversation that the worker shim starts without
// `--system-prompt-snapshot off` keeps the role text of its first launch. The test runs where
// LEGION_TEST_CLAUDE_ACP names an install of the adapter and LEGION_TEST_CLAUDE the pinned Claude Code.
func TestAClaudeCodeConversationGoesFromTheAdapterToTheWorkerShimAndBack(t *testing.T) {
	install, claude := os.Getenv("LEGION_TEST_CLAUDE_ACP"), os.Getenv("LEGION_TEST_CLAUDE")
	if install == "" || claude == "" {
		t.Skip("LEGION_TEST_CLAUDE_ACP and LEGION_TEST_CLAUDE name no adapter and no Claude Code")
	}
	wantPinned(t, "LEGION_TEST_CLAUDE", ".claude-code-pin")
	model := newStandInModel(t)
	r := liveClaude(t, install, model.URL, "synthetic-model-credential", "claude-sonnet-4-6")
	const first, shim, later = "You are the implementer.", "ROLE TEXT OF THE WORKER SHIM'S LAUNCH", "ROLE TEXT OF THE LAUNCHER'S LATER LAUNCH"
	wants := func(when string, from int, text string, others []string, turns ...string) {
		t.Helper()
		asked := model.turnsSince(from)
		if len(asked) == 0 {
			t.Fatalf("%s: Claude Code asked the model nothing with its tools", when)
		}
		for _, request := range asked {
			if !strings.Contains(request.system, text) {
				t.Errorf("%s: the system prompt lacks the launch's role text %q", when, text)
			}
			for _, other := range others {
				if strings.Contains(request.system, other) {
					t.Errorf("%s: the system prompt holds the role text %q of another launch", when, other)
				}
			}
			for _, turn := range turns {
				if !strings.Contains(request.messages, turn) {
					t.Errorf("%s: the messages lack the earlier turn %q", when, turn)
				}
			}
		}
	}

	from := model.count()
	r.join(t).asks(acp.AgentMethodSessionPrompt, "the launcher's turn", []acp.ContentBlock{acp.TextBlock("MARK ONE, the launcher's turn.")})()
	r.quiet(t)
	wants("the launcher's first launch", from, first, []string{shim, later})
	conversation, configDir := r.opened, filepath.Join(r.dir, "claude")
	r.close(t)
	transcript := claudelaunch.TranscriptPath(configDir, claudelaunch.Resolved(r.settings.Directory), conversation)
	if text, err := os.ReadFile(transcript); err != nil || !strings.Contains(string(text), "MARK ONE") {
		t.Fatalf("the adapter's conversation is not at %s with its turn: %v", transcript, err)
	}

	worker := newWorkerShimClaude(t, r, claude)
	aside := filepath.Join(r.dir, "aside.jsonl")
	if err := os.Rename(transcript, aside); err != nil {
		t.Fatal(err)
	}
	from = model.count()
	out, err := worker.turn(t, r.settings.Directory, conversation, true, true, shim, "MARK TWO, without its transcript.")
	t.Logf("the worker shim's resume of %s without the file at %s = %v: %s", conversation, transcript, err, out)
	if model.heardSince(from, "MARK ONE") {
		t.Errorf("the worker shim's resume of %s without the file at %s sent the model the adapter's turn", conversation, transcript)
	}
	if err := os.Rename(aside, transcript); err != nil {
		t.Fatal(err)
	}
	from = model.count()
	if out, err := worker.turn(t, r.settings.Directory, conversation, true, true, shim, "MARK TWO, the worker shim's turn."); err != nil {
		t.Fatalf("the worker shim's resume of %s = %v: %s", conversation, err, out)
	}
	wants("the worker shim's launch", from, shim, []string{first, later}, "MARK ONE")

	if err := os.WriteFile(filepath.Join(r.dir, "role.md"), []byte(later), 0o600); err != nil {
		t.Fatal(err)
	}
	r.open(t)
	if r.opened != conversation {
		t.Fatalf("the launcher opened the conversation %s, want %s", r.opened, conversation)
	}
	from = model.count()
	r.join(t).asks(acp.AgentMethodSessionPrompt, "the launcher's later turn", []acp.ContentBlock{acp.TextBlock("MARK THREE, the launcher's later turn.")})()
	r.quiet(t)
	wants("the launcher's later launch", from, later, []string{first, shim}, "MARK ONE", "MARK TWO")

	const kept, dropped = "FIRST ROLE TEXT OF A SNAPSHOT", "SECOND ROLE TEXT OF A SNAPSHOT"
	control, elsewhere := claudelaunch.NewSessionID(), t.TempDir()
	if out, err := worker.turn(t, elsewhere, control, false, false, kept, "MARK FOUR."); err != nil {
		t.Fatalf("the control's first launch = %v: %s", err, out)
	}
	from = model.count()
	if out, err := worker.turn(t, elsewhere, control, true, false, dropped, "MARK FIVE."); err != nil {
		t.Fatalf("the control's resume = %v: %s", err, out)
	}
	wants("the control's resume with a snapshot", from, kept, []string{dropped}, "MARK FOUR")
}

type standInModel struct {
	*httptest.Server
	mu    sync.Mutex
	asked []modelRequest
}

type modelRequest struct {
	system, messages string
	tools            int
}

func newStandInModel(t *testing.T) *standInModel {
	t.Helper()
	m := &standInModel{}
	m.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !strings.HasSuffix(req.URL.Path, "/messages") {
			return
		}
		var body struct {
			System, Messages json.RawMessage
			Tools            []json.RawMessage
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		m.mu.Lock()
		m.asked = append(m.asked, modelRequest{system: string(body.System), messages: string(body.Messages), tools: len(body.Tools)})
		m.mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []struct{ name, body string }{
			{"message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"stand-in","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`},
			{"content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"done"}}`},
			{"content_block_stop", `{"type":"content_block_stop","index":0}`},
			{"message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":1}}`},
			{"message_stop", `{"type":"message_stop"}`},
		} {
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event.name, event.body)
		}
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *standInModel) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.asked)
}

func (m *standInModel) turnsSince(from int) []modelRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(m.asked[from:]), func(request modelRequest) bool { return request.tools == 0 })
}

func (m *standInModel) heardSince(from int, text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.ContainsFunc(m.asked[from:], func(request modelRequest) bool { return strings.Contains(request.messages, text) })
}

type workerShimClaude struct {
	claude, plugins, servers, roleText string
	env                                []string
}

func newWorkerShimClaude(t *testing.T, r *liveRun, claude string) *workerShimClaude {
	t.Helper()
	dir := t.TempDir()
	w := &workerShimClaude{claude: claude, plugins: filepath.Join(dir, "plugins"), servers: filepath.Join(dir, "mcp.json"), roleText: filepath.Join(dir, "role.md"),
		env: append(slices.Clone(r.settings.Environment), claudelaunch.Environment(filepath.Join(r.dir, "claude"))...)}
	for _, plugin := range append(claudelaunch.RolePluginDirs(w.plugins, claim.RoleImplementer), w.plugins) {
		manifest := filepath.Join(plugin, ".claude-plugin", "plugin.json")
		if err := errors.Join(os.MkdirAll(filepath.Dir(manifest), 0o700),
			os.WriteFile(manifest, []byte(`{"name":"`+filepath.Base(plugin)+`","version":"1.0.0"}`), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(w.servers, []byte(`{"mcpServers":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return w
}

func (w *workerShimClaude) turn(t *testing.T, dir, session string, resume, snapshotOff bool, roleText, message string) (string, error) {
	t.Helper()
	if err := os.WriteFile(w.roleText, []byte(roleText), 0o600); err != nil {
		t.Fatal(err)
	}
	argv := claudelaunch.Argv(claudelaunch.Paths{Legion: "legion", Claude: w.claude, PluginDir: w.plugins}, claudelaunch.Args{
		Role: claim.RoleImplementer, MCPConfig: w.servers, Session: session, Resume: resume, PromptFile: w.roleText, Model: "claude-sonnet-4-6"})
	argv = argv[slices.Index(argv, "--")+1:]
	if !snapshotOff {
		at := slices.Index(argv, "--system-prompt-snapshot")
		argv = slices.Delete(argv, at, at+2)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	line, err := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []map[string]any{{"type": "text", "text": message}}}})
	if err != nil {
		t.Fatal(err)
	}
	cmd.Dir, cmd.Env, cmd.Stdin = dir, w.env, strings.NewReader(string(line)+"\n")
	out, err := cmd.CombinedOutput()
	return string(out), err
}
