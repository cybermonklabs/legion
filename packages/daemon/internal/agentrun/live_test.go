package agentrun_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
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
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/agentrun/claudecode"
	"github.com/sjawhar/legion/daemon/internal/agentrun/codex"
	"github.com/sjawhar/legion/daemon/internal/agentrun/ohmypi"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

// The live tests run a real agent program behind its real ACP adapter, or Oh My Pi, which speaks ACP itself,
// with a real model. Each one skips without the variables that name them:
//
//	LEGION_TEST_CODEX_ACP          the directory of an install of @agentclientprotocol/codex-acp
//	LEGION_TEST_CODEX              the program of Codex, the one of that install when it is empty
//	LEGION_TEST_CLAUDE_ACP         the directory of an install of @agentclientprotocol/claude-agent-acp
//	LEGION_TEST_CLAUDE             the program of Claude Code, the one of that install when it is empty
//	LEGION_TEST_OMP                the program of Oh My Pi
//	LEGION_TEST_PG_DSN             a PostgreSQL server, where Oh My Pi keeps its conversations
//	LEGION_TEST_MODEL_URL          the model gateway, which speaks OpenAI's responses API under /v1
//	LEGION_TEST_MODEL_TOKEN_FILE   the file of the gateway's bearer token
//	LEGION_TEST_MODEL_ROUTE        what the gateway puts before the name of a model, openai when it is empty
//
// scripts/e2e/agent-view.sh runs them.

// TestOwnTurnsOnCodex shows that the end of a background job of Codex reaches the agent once, and starts at
// most one turn: the end of a command and of a subagent, while the agent is idle and in a later turn, of a
// command while the model writes its last answer, and of a command after a person stopped the turn that started
// it. Such a stop also ends a subagent, and that starts no turn. The result of a command comes from the
// launcher, and the one of a subagent from Codex, which must run the second version of its subagents for that,
// also with a model that has the first by itself.
//
// When Codex dies, alone or with the launcher, the agent is told once which jobs died with it and which
// results it may not have.
//
// A case says "the model did not" when the model did other things than it was asked. Such a run says
// nothing about the launcher.
func TestOwnTurnsOnCodex(t *testing.T) {
	install := os.Getenv("LEGION_TEST_CODEX_ACP")
	gateway := os.Getenv("LEGION_TEST_MODEL_URL")
	tokenFile := os.Getenv("LEGION_TEST_MODEL_TOKEN_FILE")
	if install == "" || gateway == "" || tokenFile == "" {
		t.Skip("LEGION_TEST_CODEX_ACP, LEGION_TEST_MODEL_URL and LEGION_TEST_MODEL_TOKEN_FILE name no codex-acp and no model")
	}
	token, err := os.ReadFile(tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	const task = "with exactly the message \"Run the shell command `%s`, wait until it ends, and answer with its output only.\" "
	command := liveJob{"a command", "Call your tool exec_command once, with exactly the cmd `%s` and with yield_time_ms 1000. " +
		"Add nothing to the cmd: no `&`, no nohup, no disown and no redirection. The call returns while the command still " +
		"runs, and that is right. "}
	subagent := liveJob{"a subagent", "Call your tool spawn_agent once, for a new subagent, with a name that no earlier one has, " + task}
	secondTask := liveJob{"a second task of a subagent", "Call your tool followup_task once, for the subagent that you started last, " + task}
	commands := []liveCase{{command, whileIdle}, {command, inLastAnswer}, {command, inLaterTurn}, {command, afterStop}}
	for model, cases := range map[string][]liveCase{
		"gpt-5.4-nano": commands,
		// It calls its tools from a script.
		"gpt-6-luna":   slices.Concat(commands, []liveCase{{subagent, whileIdle}, {subagent, inLaterTurn}, {secondTask, inLaterTurn}, {subagent, byStop}}),
		"gpt-5.6-luna": {{subagent, whileIdle}}, // Codex's list of models gives it the first version.
	} {
		t.Run(model, func(t *testing.T) {
			r := liveCodex(t, install, gateway, strings.TrimSpace(string(token)), cmp.Or(os.Getenv("LEGION_TEST_MODEL_ROUTE"), "openai")+"/"+model)
			for _, tc := range cases {
				t.Run(tc.job.name+" that ends "+tc.ends, func(t *testing.T) { tc.run(t, r.rig, r.seen) })
			}
			if model == "gpt-6-luna" {
				t.Run("the launcher dies while jobs run", r.diesWithTheLauncher)
				t.Run("Codex dies while a result waits", r.diesAlone)
			}
		})
	}
}

func (r *liveRun) diesWithTheLauncher(t *testing.T) {
	before := len(r.daemon.ends())
	r.liveTurn(t, "Call your tool exec_command once, with exactly the cmd `sleep 300` and with yield_time_ms 1000. Then call your tool "+
		"spawn_agent once, for a new subagent, with a name that no earlier one has, with exactly the message \"Run the shell command "+
		"`sleep 301` and wait until it ends.\" Do not wait for either of them, and never start them again. Then end your turn at once.")
	eventually(t, 3*time.Minute, "the turn did not end", func() bool { return len(r.daemon.ends()) > before })
	if !r.seen.command("sleep 300") || !r.seen.subagent() {
		t.Fatal("the model did not leave both jobs running when its turn ended")
	}
	r.dies(t)
	r.tellsOfTheDeath(t, before+2, "These background jobs of yours still ran then.", "command `sleep 300`", "subagent ")
}

func (r *liveRun) diesAlone(t *testing.T) {
	before, known := len(r.daemon.ends()), len(r.seen.threads())
	r.liveTurn(t, "Call your tool spawn_agent once, for a new subagent, with a name that no earlier one has, with exactly the message "+
		"\"Answer with the word READY only.\" Do not wait for it, and never start it again. Then call your tool exec_command with the cmd "+
		"`sleep 24` and with yield_time_ms 30000.")
	eventually(t, 2*time.Minute, "the model did not start `sleep 24`, or its subagent did not end before that", func() bool {
		return r.seen.command("sleep 24") && len(r.seen.threads()) > known && !r.seen.subagent()
	})
	if err := exec.Command("pkill", "-KILL", "-P", strconv.Itoa(r.host.processes[len(r.host.processes)-1].cmd.Process.Pid)).Run(); err != nil {
		t.Fatalf("kill Codex below its adapter: %v", err)
	}
	r.tellsOfTheDeath(t, before+2, "These background jobs of yours had ended before", "subagent ", "command `sleep 24`")
}

// tellsOfTheDeath waits for this many ends of turns, and looks for the one message about the death.
func (r *liveRun) tellsOfTheDeath(t *testing.T, ends int, parts ...string) {
	t.Helper()
	eventually(t, 3*time.Minute, "the turn after the death did not end", func() bool { return len(r.daemon.ends()) >= ends })
	time.Sleep(15 * time.Second)
	if got := len(r.daemon.ends()); got != ends || r.daemon.last().Turn != "" {
		t.Errorf("%d turns ended and the turn %q runs, want %d and none", got, r.daemon.last().Turn, ends)
	}
	var told []string
	for _, row := range rowsOf(t, r.rig, r.opened) {
		if text := row.text(); row.Payload.Role == "user" && strings.Contains(text, parts[0]) {
			told = append(told, text)
		}
	}
	if len(told) != 1 || slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(told[0], part) }) {
		t.Errorf("the agent was told %q, want one message with %q", told, parts)
	}
	wantHeld(t, r.rig)
}

const (
	whileIdle    = "while the agent is idle"
	inLastAnswer = "while the model writes its last answer"
	inLaterTurn  = "in a later turn"
	afterStop    = "after a stop"
	byStop       = "by a stop"
)

type liveJob struct{ name, ask string }

type liveCase struct {
	job  liveJob
	ends string
}

func (tc liveCase) run(t *testing.T, r *rig, seen *recorder) {
	free := func() bool { return r.daemon.last().Turn == "" }
	eventually(t, 2*time.Minute, "the turn of the case before did not end", free)
	before := len(r.daemon.ends())
	// Nobody can know the job's output before it ends: the kernel makes it then.
	kept, file := filepath.Join(r.dir, uuid.NewString()), filepath.Join(r.settings.Directory, uuid.NewString()+".txt")
	// The subagent can wait 30 seconds with one call, and answers with nothing when its command takes longer.
	seconds, then := "25", "Now end your turn at once."
	if tc.ends == inLastAnswer {
		seconds, then = "6", "Now, after that one call, call no other tool. Answer this message at once with a text: all the numbers from 1 to 600, each spelled out in English words on a line of its own. Leave none out, and say nothing about the command."
	}
	command := "sleep " + seconds + "; tee " + kept + " < /proc/sys/kernel/random/uuid"
	over := func() bool { return len(r.daemon.ends()) > before }
	ask := fmt.Sprintf(tc.job.ask+"Do not wait for it, do not ask for its output, and never look for it in a file. When its output reaches you later, "+
		"write exactly that output into the file %s with one call of exec_command with yield_time_ms 30000, and then end your turn. ", command, file)
	runs := func() bool { return seen.command(command) || tc.job.name != "a command" && seen.subagent() }
	if tc.ends == afterStop || tc.ends == byStop {
		turn := r.liveTurn(t, ask+"Now, right after that one call and before you end this turn, call exec_command with the cmd `sleep 300` and with yield_time_ms 30000.")
		eventually(t, time.Minute, "the model did not start the job and `sleep 300`",
			func() bool { return runs() && seen.command("sleep 300") })
		answer := send(r, launcherwire.StopRequest{ID: uuid.NewString(), Conversation: r.opened, Turn: turn},
			launcherwire.DecodeStopAnswer).within(time.Minute)
		t.Logf("the stop: %+v", answer)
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
	turns, copies, quiet := 1, 0, 40*time.Second // The job would have ended by then.
	if tc.ends != byStop {
		turns, copies, quiet = 2, 1, 15*time.Second
		if tc.ends != inLastAnswer && !runs() {
			t.Fatal("the model did not leave the job running when its turn ended")
		}
		if tc.ends == inLaterTurn {
			r.liveTurn(t, "Call exec_command with the cmd `sleep 25` and with yield_time_ms 30000. When it has ended, make the same "+
				"call once more. As soon as the output of the job from before reaches you, write it into its file as I asked. "+
				"End your turn when both calls have ended.")
		}
		eventually(t, 4*time.Minute, "the agent did not write the job's output", func() bool {
			got, _ := os.ReadFile(file)
			made, _ := os.ReadFile(kept)
			return len(made) > 0 && strings.Contains(string(got), strings.TrimSpace(string(made)))
		})
		eventually(t, 2*time.Minute, "the turn with the result did not end", free)
	}
	time.Sleep(quiet)
	eventually(t, 2*time.Minute, "a second turn did not end", free)
	ends := r.daemon.ends()[before:]
	for _, end := range ends {
		t.Logf("the turn %s: %s", end.Turn, end.Reason)
	}
	if len(ends) != turns {
		t.Errorf("%d turns, want %d: the one that started the job, and one more if the job ended by itself", len(ends), turns)
	}
	rows := rowsOf(t, r, r.opened)
	made, err := os.ReadFile(kept)
	if (err == nil) != (tc.ends != byStop) {
		t.Errorf("the job ended %s, and its output: %q, %v", tc.ends, made, err)
	}
	if got := given(rows, strings.TrimSpace(string(made))); len(got) != copies {
		t.Errorf("the model got the result %d times, want %d: %+v", len(got), copies, got)
	}
	for _, thread := range seen.threads() {
		if first := rowsOf(t, r, thread)[0].Payload; first.Subagents != "v2" {
			t.Errorf("the subagent %s has the version %q of Codex's subagents, want v2", thread, first.Subagents)
		}
	}
	if tc.ends == byStop {
		if seen.subagent() {
			t.Error("the updates, which each client gets, still show the subagent as running")
		}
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

// codexRow is a row of a conversation, as Codex keeps it.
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

// given are the rows that brought this output of a job to the model: a message of the launcher or of Codex,
// and what the tools gave back with which the model can wait for a job. Other calls hold what the model
// wrote itself.
func given(rows []codexRow, output string) []codexRow {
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
			got = append(got, row)
		}
	}
	return got
}

func eventually(t *testing.T, wait time.Duration, not string, holds func() bool) {
	t.Helper()
	for deadline := time.Now().Add(wait); !holds(); time.Sleep(200 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%s in %s", not, wait)
		}
	}
}

// liveRun is a runner with a real agent program, which can die and start again.
type liveRun struct {
	*rig
	prepare func() (agentrun.Program, error)
	seen    *recorder
	host    *liveHost
}

func newLiveRun(t *testing.T, directories ...string) *liveRun {
	t.Helper()
	dir, err := os.MkdirTemp("", "own-turns-")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range append(directories, "work", "home") {
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r := &liveRun{rig: &rig{t: t, dir: dir, daemon: &daemon{}, settings: agentrun.Settings{
		Agent:          agentrun.Agent{Issue: "LEG-7", Role: "leg-7-implementer"},
		Run:            "live",
		Directory:      filepath.Join(dir, "work"),
		Environment:    []string{"PATH=/usr/local/bin:/usr/bin:/bin", "LANG=C.UTF-8", "HOME=" + filepath.Join(dir, "home")},
		SkillInstaller: "/bin/true",
		RoleType:       "implementer",
		NewTries:       1,
		Socket:         filepath.Join(dir, "agent.sock"),
		Clients:        filepath.Join(dir, "acp.sock"),
		Journal:        filepath.Join(dir, "journal"),
		Saved:          filepath.Join(dir, "saved"),
		Log:            slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelInfo})),
	}}}
	r.writes(t, "role.md", "You are the implementer.")
	return r
}

func (r *liveRun) writes(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *liveRun) program(t *testing.T, adapter, program string) (command []string) {
	t.Helper()
	version, err := exec.Command(program, "--version").Output()
	if err != nil {
		t.Fatalf("ask %s for its version: %v", program, err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the run's directory: %s, and the program: %s", r.dir, strings.TrimSpace(string(version)))
	return []string{node, adapter}
}

func (r *liveRun) starts(t *testing.T, prepare func() (agentrun.Program, error)) *liveRun {
	t.Helper()
	r.prepare = prepare
	r.open(t)
	t.Cleanup(func() {
		r.close(t)
		if err := clearRun(r.dir); err != nil {
			t.Errorf("the run's directory %s is not cleared: %v", r.dir, err)
		}
	})
	return r
}

func liveCodex(t *testing.T, install, gateway, token, model string) *liveRun {
	t.Helper()
	r := newLiveRun(t, "codex")
	r.writes(t, "codex/config.toml", strings.Join([]string{
		`model_provider = "gateway"`,
		`model_reasoning_effort = "low"`,
		`check_for_update_on_startup = false`,
		`[model_providers.gateway]`,
		`name = "gateway"`,
		`base_url = "` + strings.TrimSuffix(gateway, "/") + `/v1"`,
		`wire_api = "responses"`,
		`env_key = "LEGION_TEST_MODEL_KEY"`,
	}, "\n"))
	r.settings.Environment = append(r.settings.Environment, "LEGION_TEST_MODEL_KEY="+token)
	program := cmp.Or(os.Getenv("LEGION_TEST_CODEX"), filepath.Join(install, "node_modules/@openai/codex-linux-x64/vendor/x86_64-unknown-linux-musl/bin/codex"))
	settings := codex.Settings{
		Adapter:     r.program(t, filepath.Join(install, "node_modules/@agentclientprotocol/codex-acp/dist/index.js"), program),
		Codex:       program,
		Environment: r.settings.Environment,
		Directory:   r.settings.Directory,
		Home:        filepath.Join(r.dir, "codex"),
		Socket:      r.settings.Socket,
		RoleText:    filepath.Join(r.dir, "role.md"),
		Model:       model,
	}
	return r.starts(t, func() (agentrun.Program, error) { return codex.Prepare(settings) })
}

func liveClaude(t *testing.T, install, gateway, token, model string) *liveRun {
	t.Helper()
	r := newLiveRun(t, "claude", "tmp")
	r.settings.Environment = append(r.settings.Environment, "ANTHROPIC_BASE_URL="+gateway, "ANTHROPIC_AUTH_TOKEN="+token, "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	program := cmp.Or(os.Getenv("LEGION_TEST_CLAUDE"), filepath.Join(install, "node_modules/@anthropic-ai/claude-agent-sdk-linux-x64/claude"))
	settings := claudecode.Settings{
		Adapter:     r.program(t, filepath.Join(install, "node_modules/@agentclientprotocol/claude-agent-acp/dist/index.js"), program),
		Claude:      program,
		Environment: r.settings.Environment,
		Directory:   r.settings.Directory,
		ConfigDir:   filepath.Join(r.dir, "claude"),
		Temporary:   filepath.Join(r.dir, "tmp"),
		Socket:      r.settings.Socket,
		RoleText:    filepath.Join(r.dir, "role.md"),
		Model:       model,
	}
	return r.starts(t, func() (agentrun.Program, error) { return claudecode.Prepare(settings) })
}

// liveOmp runs the program of Oh My Pi, which speaks ACP itself, with its conversations in a database of the
// server that LEGION_TEST_PG_DSN names, as in a pod. The gateway is its one provider, over Anthropic's messages API,
// and summary compaction keeps no recent message, so that a compaction of a short conversation shows.
func liveOmp(t *testing.T, program, gateway, token, model string) *liveRun {
	t.Helper()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip("LEGION_TEST_PG_DSN names no database server for Oh My Pi's conversations")
	}
	_, dsnFile := testdb.DSNFile(t, "legion_agentrun_omp_live")
	conn, err := ompsessions.Connect(context.Background(), dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	err = ompsessions.CreateTables(context.Background(), conn)
	_ = conn.Close(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	r := newLiveRun(t)
	if err := os.MkdirAll(filepath.Join(r.dir, "home", ".omp", "agent"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.writes(t, "home/.omp/agent/models.yml", strings.Join([]string{
		"providers:",
		"  gateway:",
		"    baseUrl: " + strings.TrimSuffix(gateway, "/"),
		"    api: anthropic-messages",
		"    apiKey: " + token,
		"    models:",
		"      - id: " + model,
		"        name: the model",
		"        contextWindow: 128000",
		"        maxTokens: 8000",
	}, "\n")+"\n")
	r.writes(t, "home/.omp/agent/config.yml", "modelRoles:\n  default: gateway/"+model+"\ncompaction:\n  keepRecentTokens: 0\n")
	r.settings.Environment = append(r.settings.Environment, ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
		ompsessions.DSNFileVariable+"="+dsnFile, "DO_NOT_TRACK=1")
	version, err := exec.Command(program, "--version").Output()
	if err != nil {
		t.Fatalf("ask %s for its version: %v", program, err)
	}
	t.Logf("the run's directory: %s, and the program: %s", r.dir, strings.TrimSpace(string(version)))
	settings := ohmypi.Settings{
		Program:     []string{program, "acp"},
		Environment: r.settings.Environment,
		Directory:   r.settings.Directory,
		Socket:      r.settings.Socket,
		RoleText:    filepath.Join(r.dir, "role.md"),
		Model:       "gateway/" + model,
	}
	return r.starts(t, func() (agentrun.Program, error) { return ohmypi.Prepare(settings) })
}

// open starts the runner, in the conversation of the run before.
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
	r.seen = &recorder{Program: program, updates: updates, commands: make(map[acp.ToolCallId]string), subagents: make(map[acp.SessionId]bool)}
	r.host = &liveHost{errors: r.settings.Log}
	r.settings.Conversation = r.opened
	ctx, stop := context.WithCancel(context.Background())
	listener, clients := &pipes{open: make(chan net.Conn), closed: make(chan struct{})}, &pipes{open: make(chan net.Conn), closed: make(chan struct{})}
	ended := make(chan error, 1)
	r.listener, r.clients, r.ended, r.stop = listener, clients, ended, stop
	settings, seen, host, known := r.settings, r.seen, r.host, len(r.daemon.all())
	go func() { ended <- agentrun.RunOn(ctx, settings, seen, host, r.daemon, listener, clients, time.Now) }()
	eventually(t, 2*time.Minute, "the conversation did not open", func() bool { return len(r.daemon.all()) > known && r.daemon.last().Conversation != "" })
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

// dies ends the launcher and Codex at once, and starts them again on the journal as it stood then.
func (r *liveRun) dies(t *testing.T) {
	t.Helper()
	died := r.settings.Journal + ".died"
	if err := os.CopyFS(died, os.DirFS(r.settings.Journal)); err != nil {
		t.Fatal(err)
	}
	told := r.daemon.ends()
	r.close(t)
	r.daemon.set(func(d *daemon) { d.got = told })
	if err := errors.Join(os.RemoveAll(r.settings.Journal), os.Rename(died, r.settings.Journal)); err != nil {
		t.Fatal(err)
	}
	r.open(t)
}

// clearRun leaves what a reader needs of a run: the updates, the conversations, the journal and the role's
// text. Codex adds 140 MB to them in each run.
func clearRun(dir string) error {
	stays := []string{"claude", "codex", "codex/sessions", "journal", "role.md", "updates.jsonl"}
	var failed []error
	for _, pattern := range []string{"*", "codex/*"} {
		found, _ := filepath.Glob(filepath.Join(dir, pattern))
		for _, path := range found {
			if name, err := filepath.Rel(dir, path); err != nil || !slices.Contains(stays, name) {
				failed = append(failed, err, os.RemoveAll(path))
			}
		}
	}
	return errors.Join(failed...)
}

// liveTurn starts a turn and returns its ID.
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

// recorder writes each update of the program into the run's directory, with the job's end that the
// launcher read in it, and knows which jobs run.
type recorder struct {
	agentrun.Program
	updates *os.File

	mu        sync.Mutex
	commands  map[acp.ToolCallId]string
	subagents map[acp.SessionId]bool
}

func (p *recorder) Update(update acpclient.Update) agentrun.Signal {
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
			Call    acp.ToolCallId `json:"toolCallId"`
			Title   string         `json:"title"`
			Status  string         `json:"status"`
			Session acp.SessionId  `json:"sessionId"`
			State   *struct {
				State string `json:"state"`
			} `json:"state"`
		} `json:"update"`
	}
	if json.Unmarshal(update.Raw, &line) != nil || p.Nested(update) {
		return signal
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch u := line.Update; {
	case update.Kind == "tool_call":
		p.commands[u.Call] = u.Title
	case u.Status == "completed" || u.Status == "failed":
		delete(p.commands, u.Call)
	case update.Kind == "subagent_update" && u.State != nil:
		p.subagents[u.Session] = u.State.State == "running"
	}
	return signal
}

// command says whether this command of the agent runs, and subagent whether any subagent does.
func (p *recorder) command(title string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(slices.Collect(maps.Values(p.commands)), title)
}

func (p *recorder) subagent() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Contains(slices.Collect(maps.Values(p.subagents)), true)
}

// threads are the threads of Codex in which the agent's subagents ran.
func (p *recorder) threads() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	var all []string
	for session := range p.subagents {
		all = append(all, string(session[strings.LastIndexByte(string(session), ':')+1:]))
	}
	return all
}

// liveHost starts each command as a process of this machine, in a process group of its own.
type liveHost struct {
	errors    *slog.Logger
	processes []*liveProcess
}

func (h *liveHost) Start(_ context.Context, command agentrun.Command) (agentrun.Process, error) {
	cmd := exec.Command(command.Argv[0], command.Argv[1:]...)
	cmd.Env, cmd.Dir = command.Environment, command.Directory
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = logWriter{h.errors}
	inRead, inWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	outRead, outWrite, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdin, cmd.Stdout = inRead, outWrite
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	_, _ = inRead.Close(), outWrite.Close()
	p := &liveProcess{cmd: cmd, in: inWrite, out: outRead, exited: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	h.processes = append(h.processes, p)
	return p, nil
}

func (*liveHost) Run(context.Context, agentrun.Command) error { return nil }

func (h *liveHost) end() {
	for _, p := range h.processes {
		_ = p.End(context.Background())
	}
}

type liveProcess struct {
	cmd     *exec.Cmd
	in, out *os.File
	exited  chan struct{}
	err     error
}

func (p *liveProcess) Read(b []byte) (int, error)  { return p.out.Read(b) }
func (p *liveProcess) Write(b []byte) (int, error) { return p.in.Write(b) }
func (p *liveProcess) Close() error                { return errors.Join(p.in.Close(), p.out.Close()) }

func (p *liveProcess) Wait() error {
	<-p.exited
	return p.err
}

func (p *liveProcess) End(ctx context.Context) error {
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	select {
	case <-p.exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type logWriter struct{ log *slog.Logger }

func (w logWriter) Write(b []byte) (int, error) {
	w.log.Info("the program wrote", "text", strings.TrimSpace(string(b)))
	return len(b), nil
}
