package dispatchtool

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	thread      = "0199a3c2-7e1f-7a10-9b44-3c5d6e7f8a90"
	otherThread = "0199a3c2-7e1f-7a10-9b44-000000000001"

	fakeVar   = "DISPATCHTOOL_TEST_FAKE"
	recordVar = "DISPATCHTOOL_TEST_RECORD"
	exitVar   = "DISPATCHTOOL_TEST_EXIT"
	stdoutVar = "DISPATCHTOOL_TEST_STDOUT"
	stderrVar = "DISPATCHTOOL_TEST_STDERR"
	modeVar   = "DISPATCHTOOL_TEST_MODE"

	invalidArguments = "dispatch: the tool takes args (a list of strings) and an optional stdin\n[exit 2]"
)

type call struct {
	Args  []string `json:"args"`
	Stdin string   `json:"stdin"`
	Cwd   string   `json:"cwd"`
	Env   []string `json:"env"`
}

func TestMain(m *testing.M) {
	if os.Getenv(fakeVar) == "1" {
		os.Exit(fakeDispatch())
	}
	os.Exit(m.Run())
}

func fakeDispatch() int {
	stdin, err := io.ReadAll(os.Stdin)
	if err != nil {
		return 97
	}
	cwd, err := syscall.Getwd()
	if err != nil {
		return 97
	}
	line, err := json.Marshal(call{Args: os.Args[1:], Stdin: string(stdin), Cwd: cwd, Env: os.Environ()})
	if err != nil {
		return 97
	}
	file, err := os.OpenFile(os.Getenv(recordVar), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return 97
	}
	_, err = file.Write(append(line, '\n'))
	if errors.Join(err, file.Close()) != nil {
		return 97
	}
	_, _ = os.Stdout.WriteString(os.Getenv(stdoutVar))
	_, _ = os.Stderr.WriteString(os.Getenv(stderrVar))
	switch os.Getenv(modeVar) {
	case "hang":
		time.Sleep(10 * time.Minute)
	case "term":
		_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
		time.Sleep(10 * time.Minute)
	}
	code, _ := strconv.Atoi(os.Getenv(exitVar))
	return code
}

type fixture struct {
	dir    string
	home   string
	record string
	runner Runner
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f := &fixture{dir: dir, home: filepath.Join(dir, "home"), record: filepath.Join(dir, "calls.jsonl")}
	if err := os.Mkdir(f.home, 0o755); err != nil {
		t.Fatal(err)
	}
	f.runner = Runner{
		Thread:  thread,
		Binary:  binary,
		Environ: []string{"HOME=" + f.home, "PATH=/usr/bin:/bin", fakeVar + "=1", recordVar + "=" + f.record},
		Cwd:     dir,
	}
	return f
}

func (f *fixture) setEnv(name, value string) {
	f.runner.Environ = append(slices.DeleteFunc(slices.Clone(f.runner.Environ), func(entry string) bool {
		return strings.HasPrefix(entry, name+"=")
	}), name+"="+value)
}

func (f *fixture) call(t *testing.T, ctx context.Context, meta mcp.Meta, arguments string) (string, bool) {
	t.Helper()
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Meta: meta, Name: "dispatch"}}
	if arguments != "" {
		req.Params.Arguments = json.RawMessage(arguments)
	}
	res, err := f.runner.Handle(ctx, req)
	if err != nil {
		t.Fatalf("Handle returned the error %v; want a tool result", err)
	}
	if res == nil {
		t.Fatal("Handle returned no result")
	}
	if len(res.Content) != 1 {
		t.Fatalf("Handle returned %d content items; want one text", len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("Handle returned %T; want *mcp.TextContent", res.Content[0])
	}
	return text.Text, res.IsError
}

func (f *fixture) calls(t *testing.T) []call {
	t.Helper()
	data, err := os.ReadFile(f.record)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var calls []call
	for line := range strings.Lines(string(data)) {
		var c call
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatalf("the fake recorded %q: %v", line, err)
		}
		calls = append(calls, c)
	}
	return calls
}

func (f *fixture) only(t *testing.T) call {
	t.Helper()
	calls := f.calls(t)
	if len(calls) != 1 {
		t.Fatalf("the fake dispatch ran %d times; want once", len(calls))
	}
	return calls[0]
}

func threadMeta(id any) mcp.Meta { return mcp.Meta{"threadId": id} }

func envOf(c call) map[string]string {
	env := map[string]string{}
	for _, entry := range c.Env {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

func realPath(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func mkdir(t *testing.T, path string) string {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestToolAdvertisesTodaysDispatchSchema(t *testing.T) {
	t.Parallel()
	tool := Tool()
	if tool == nil {
		t.Fatal("Tool() = nil")
	}
	if tool.Name != "dispatch" {
		t.Errorf("Name = %q, want dispatch", tool.Name)
	}
	data, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Type       string   `json:"type"`
		Required   []string `json:"required"`
		Properties map[string]struct {
			Type        string `json:"type"`
			Description string `json:"description"`
			Items       *struct {
				Type string `json:"type"`
			} `json:"items"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	args, stdin := schema.Properties["args"], schema.Properties["stdin"]
	if schema.Type != "object" || !slices.Equal(schema.Required, []string{"args"}) || len(schema.Properties) != 2 ||
		args.Type != "array" || args.Items == nil || args.Items.Type != "string" || stdin.Type != "string" ||
		!strings.Contains(args.Description, `["search", "--query", "merge queue"]`) || !strings.Contains(stdin.Description, "--body-file -") {
		t.Errorf("the input schema is %s; want an object that requires args, an array of strings, and takes an optional string stdin, with today's descriptions", data)
	}
	for _, phrase := range []string{
		"Run allowed Dispatch commands as this session, outside Codex's sandbox.",
		"`dispatch proxy serve` and `dispatch auth login` only in a terminal",
		"start a process you name, change shared sign-in, write to a host path you name or print a credential",
		"`dispatch api` accepts only GET here. Omit `--method` and `--method-file`.",
		"Omit `--project` and `--project-file`.",
		"If it says `stopped by`, check whether any write took effect before retrying.",
	} {
		if !strings.Contains(tool.Description, phrase) {
			t.Errorf("the description lacks %q:\n%s", phrase, tool.Description)
		}
	}
	if strings.Contains(tool.Description, "`dispatch login`") || strings.Contains(tool.Description, "`dispatch proxy`") {
		t.Errorf("the description names a form that the Go dispatch retires:\n%s", tool.Description)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "dispatchtool-test", Version: "0"}, nil)
	server.AddTool(tool, Runner{}.Handle)
}

func TestRunsTheSiblingBinaryAndNeverOneOnPath(t *testing.T) {
	f := newFixture(t)
	onPath := mkdir(t, filepath.Join(f.dir, "on-path"))
	marker := filepath.Join(f.dir, "path-dispatch-ran")
	if err := os.WriteFile(filepath.Join(onPath, "dispatch"), []byte("#!/bin/sh\necho ran > "+marker+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", onPath+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.setEnv("PATH", onPath+":relative/bin::./bin:/usr/bin")
	text, isError := f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","list"]}`)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the dispatch on PATH ran")
	}
	c := f.only(t)
	if isError || text != "[exit 0]" {
		t.Errorf("result = %q (isError %v); want [exit 0]", text, isError)
	}
	if got, want := envOf(c)["PATH"], onPath+":/usr/bin"; got != want {
		t.Errorf("the child's PATH = %q; want the absolute entries of agent-host's PATH, %q", got, want)
	}

	f.setEnv("PATH", "relative/bin:./bin")
	f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","list"]}`)
	calls := f.calls(t)
	if got, want := envOf(calls[len(calls)-1])["PATH"], "/usr/local/bin:/usr/bin:/bin"; got != want {
		t.Errorf("with no absolute PATH entry, the child's PATH = %q; want %q", got, want)
	}

	for _, binary := range []string{"", "dispatch", "./dispatch"} {
		f.runner.Binary = binary
		text, isError := f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","list"]}`)
		if !isError || !strings.HasSuffix(text, "\n[exit 2]") || !strings.Contains(text, "absolute") {
			t.Errorf("Binary %q: result = %q (isError %v); want a refusal that asks for an absolute path, ending [exit 2]", binary, text, isError)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the dispatch on PATH ran")
	}
	if len(f.calls(t)) != 2 {
		t.Errorf("a Binary that is not absolute ran the fake")
	}
}

func TestPassesArgvAndStdinExactly(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	args := []string{"comment", "create", "--body-file", "-", "", "two words", "line\nbreak", "ünïcödé", "--quote=a=b", "'\"$HOME`"}
	stdin := "first line\n\tsecond $HOME\n\x00 and a NUL\n"
	arguments, err := json.Marshal(map[string]any{"args": args, "stdin": stdin})
	if err != nil {
		t.Fatal(err)
	}
	f.call(t, t.Context(), threadMeta(thread), string(arguments))
	c := f.only(t)
	if !slices.Equal(c.Args, args) {
		t.Errorf("argv = %q; want %q", c.Args, args)
	}
	if c.Stdin != stdin {
		t.Errorf("stdin = %q; want %q", c.Stdin, stdin)
	}

	f.call(t, t.Context(), threadMeta(thread), `{"args":["inbox","view"]}`)
	if calls := f.calls(t); calls[1].Stdin != "" || !slices.Equal(calls[1].Args, []string{"inbox", "view"}) {
		t.Errorf("a call without stdin ran %q with stdin %q; want argv [inbox view] and empty stdin", calls[1].Args, calls[1].Stdin)
	}
}

func writeRollout(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRunsInTheThreadsLatestTurnDirectory(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	first := mkdir(t, filepath.Join(f.dir, "first turn"))
	last := mkdir(t, filepath.Join(f.dir, "last turn"))
	recorded := mkdir(t, filepath.Join(f.dir, "recorded"))
	rollout := filepath.Join(f.dir, "rollout-2027-01-02T10-00-00-"+thread+".jsonl")
	writeRollout(t, rollout,
		`{"timestamp":"2027-01-02T10:00:00.000Z","type":"session_meta","payload":{"id":"`+thread+`","cwd":"`+recorded+`"}}`,
		`{"timestamp":"2027-01-02T10:00:01.000Z","type":"turn_context","payload":{"cwd":"`+first+`","model":"gpt"}}`,
		`{"timestamp":"2027-01-02T10:05:00.000Z","type":"turn_context","payload":{"cwd":"`+last+`","model":"gpt"}}`,
		`{"timestamp":"2027-01-02T10:05:01.000Z","type":"event_msg","payload":{"type":"turn_context","cwd":"/nowhere"}}`,
		`{"timestamp":"2027-01-02T10:05:02.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"\"turn_context\" cwd /nowhere"}]}}`,
		`{"timestamp":"2027-01-02T10:05:03.000Z","type":"turn_con`,
	)
	for _, row := range []struct {
		name       string
		transcript string
		cwd        string
		want       string
	}{
		{"the rollout's last turn_context", rollout, recorded, last},
		{"no rollout: the recorded cwd", "", recorded, recorded},
		{"a rollout that is gone: the recorded cwd", filepath.Join(f.dir, "gone.jsonl"), recorded, recorded},
		{"no rollout and no recorded cwd: the home directory", "", "", f.home},
	} {
		f.runner.Transcript, f.runner.Cwd = row.transcript, row.cwd
		before := len(f.calls(t))
		f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","list"]}`)
		calls := f.calls(t)
		if len(calls) != before+1 {
			t.Fatalf("%s: the fake did not run", row.name)
		}
		if got, want := calls[len(calls)-1].Cwd, realPath(t, row.want); got != want {
			t.Errorf("%s: the child ran in %q; want %q", row.name, got, want)
		}
	}
}

func TestChildEnvironmentNamesOnlyTheCallingThread(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	stripped := []string{
		"ENVOY_SESSION_ID", "OMP_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CLAUDE_SESSION_ID", "AGENT_SESSION_OMP_ID",
		"DISPATCH_SESSION_ID", "ENVOY_AGENT_SOCKET", "ENVOY_AGENT_SOCKET_KIND",
	}
	for _, name := range stripped {
		f.setEnv(name, otherThread)
	}
	f.setEnv("CODEX_THREAD_ID", otherThread)
	f.setEnv("CODEX_HOME", "/elsewhere/codex")
	f.setEnv("DISPATCH_HOST", "claude")
	f.setEnv("ENVOY_CONFIG_FILE", "/elsewhere/envoy.json")
	f.setEnv("KEEP_ME", "kept=as is")
	f.setEnv("DISPATCH_TOKEN_FILE", "tokens/dispatch")
	f.setEnv("CIPHER_TOKEN_FILE", "  cipher/token  ")
	f.setEnv("DISPATCH_STATE_DIR", "/abs/state/../state/")
	f.runner.Home = filepath.Join(f.dir, "codex-home")
	f.runner.ConfigFile = filepath.Join(f.dir, "envoy.json")

	f.call(t, t.Context(), threadMeta(thread), `{"args":["inbox","view"]}`)
	env := envOf(f.only(t))
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"CODEX_THREAD_ID":     thread,
		"CODEX_HOME":          f.runner.Home,
		"DISPATCH_HOST":       "codex",
		"ENVOY_CONFIG_FILE":   f.runner.ConfigFile,
		"KEEP_ME":             "kept=as is",
		"DISPATCH_TOKEN_FILE": filepath.Join(wd, "tokens", "dispatch"),
		"CIPHER_TOKEN_FILE":   filepath.Join(wd, "cipher", "token"),
		"DISPATCH_STATE_DIR":  "/abs/state",
	} {
		if got, ok := env[name]; !ok || got != want {
			t.Errorf("the child's %s = %q (set %v); want %q", name, got, ok, want)
		}
	}
	for _, name := range stripped {
		if value, ok := env[name]; ok {
			t.Errorf("the child inherited %s=%q; want it stripped", name, value)
		}
	}
}

func TestCodexHomeFallsBackToTheEnvironmentThenHome(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.setEnv("CODEX_HOME", "/from/environ/codex")
	f.call(t, t.Context(), threadMeta(thread), `{"args":["inbox","view"]}`)
	f.runner.Environ = slices.DeleteFunc(f.runner.Environ, func(entry string) bool { return strings.HasPrefix(entry, "CODEX_HOME=") })
	f.call(t, t.Context(), threadMeta(thread), `{"args":["inbox","view"]}`)
	f.setEnv("CODEX_HOME", "")
	f.call(t, t.Context(), threadMeta(thread), `{"args":["inbox","view"]}`)
	calls := f.calls(t)
	if len(calls) != 3 {
		t.Fatalf("the fake ran %d times; want 3", len(calls))
	}
	for i, want := range []string{"/from/environ/codex", filepath.Join(f.home, ".codex"), filepath.Join(f.home, ".codex")} {
		if got := envOf(calls[i])["CODEX_HOME"]; got != want {
			t.Errorf("call %d: CODEX_HOME = %q; want %q", i, got, want)
		}
	}
	if _, ok := envOf(calls[0])["ENVOY_CONFIG_FILE"]; ok {
		t.Errorf("with no ConfigFile and none inherited, the child has ENVOY_CONFIG_FILE")
	}
}

func TestRefusedCommandsRunNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, row := range []struct {
		class string
		args  []string
		says  string
	}{
		{"process", []string{"proxy", "serve", "--", "sh", "-c", "id"}, "starts the caller-named command as a host process outside Codex's sandbox"},
		{"shared sign-in", []string{"auth", "login"}, "replaces the machine's shared device sign-in"},
		{"host file", []string{"login"}, "replaces the shared device-login file"},
		{"credential", []string{"envoy-request", "sign", "--method", "GET", "--url", "https://envoy.example"}, "prints this machine's live Envoy credential"},
		{"Legion daemon", []string{"issue", "close", "INFRA-1", "--reason", "merged"}, "signs its request to the Legion daemon"},
		{"api write", []string{"api", "--path", "/api/v2/issues/INFRA-1", "--method", "PATCH"}, "api --method is not allowed through Codex's dispatch tool because it can send a write"},
		{"job result", []string{"result", "record", "--project", "INFRA"}, "result record --project is not allowed through Codex's dispatch tool because it records a CI job result"},
		{"retired api write", []string{"lens", "--issue", "INFRA-1"}, "dispatch api"},
		{"extra arguments", []string{"task", "start", "--task", "t1"}, "dispatch: task start does not accept extra arguments"},
		{"unsupported", []string{"frobnicate"}, `dispatch: subcommand "frobnicate" is not supported by Codex's dispatch tool`},
		{"one element with two words", []string{"issue close", "INFRA-1"}, "pass each word of the subcommand as a separate element"},
		{"a flag before the verb", []string{"issue", "--reason=merged", "close", "INFRA-1"}, "signs its request to the Legion daemon"},
	} {
		arguments, err := json.Marshal(map[string]any{"args": row.args})
		if err != nil {
			t.Fatal(err)
		}
		text, isError := f.call(t, t.Context(), threadMeta(thread), string(arguments))
		if !isError || !strings.HasSuffix(text, "\n[exit 2]") || !strings.Contains(text, row.says) {
			t.Errorf("%s %q: result = %q (isError %v); want an error that says %q and ends [exit 2]", row.class, row.args, text, isError, row.says)
		}
		if calls := f.calls(t); len(calls) != 0 {
			t.Fatalf("%s %q: the fake dispatch ran %q", row.class, row.args, calls[0].Args)
		}
	}
	f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","update","INFRA-1","--needs","INFRA-2"]}`)
	if c := f.only(t); !slices.Equal(c.Args, []string{"issue", "update", "INFRA-1", "--needs", "INFRA-2"}) {
		t.Errorf("an allowed command ran %q", c.Args)
	}
}

func TestCallsThatNameNoOrAnotherThreadRunNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, row := range []struct {
		name string
		meta mcp.Meta
		says []string
	}{
		{"no _meta", nil, []string{"this call names no Codex thread in _meta.threadId, so the dispatch tool ran nothing"}},
		{"no threadId", mcp.Meta{"progressToken": 1}, []string{"names no Codex thread"}},
		{"a number", threadMeta(7), []string{"names no Codex thread"}},
		{"not a UUID", threadMeta("thread-1"), []string{"names no Codex thread"}},
		{"another thread", threadMeta(otherThread), []string{otherThread, thread, "ran nothing"}},
	} {
		text, isError := f.call(t, t.Context(), row.meta, `{"args":["inbox","view"]}`)
		if !isError || !strings.HasPrefix(text, "dispatch: ") || !strings.HasSuffix(text, "\n[exit 2]") {
			t.Errorf("%s: result = %q (isError %v); want a dispatch: refusal ending [exit 2]", row.name, text, isError)
		}
		for _, says := range row.says {
			if !strings.Contains(text, says) {
				t.Errorf("%s: result = %q; want it to say %q", row.name, text, says)
			}
		}
		if calls := f.calls(t); len(calls) != 0 {
			t.Fatalf("%s: the fake dispatch ran as %q", row.name, envOf(calls[0])["CODEX_THREAD_ID"])
		}
	}
	f.call(t, t.Context(), threadMeta(strings.ToUpper(thread)), `{"args":["inbox","view"]}`)
	if got := envOf(f.only(t))["CODEX_THREAD_ID"]; got != thread {
		t.Errorf("the thread in upper case ran as %q; want %q", got, thread)
	}
}

func TestInvalidArgumentsRunNothing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, arguments := range []string{
		"", "null", "[]", `"issue list"`, `{}`, `{"args":null}`, `{"args":"issue list"}`, `{"args":["issue",1]}`,
		`{"args":["issue",null]}`, `{"args":["issue","list"],"stdin":null}`, `{"args":["issue","list"],"stdin":5}`,
	} {
		text, isError := f.call(t, t.Context(), threadMeta(thread), arguments)
		if !isError || text != invalidArguments {
			t.Errorf("arguments %s: result = %q (isError %v); want %q", arguments, text, isError, invalidArguments)
		}
	}
	if calls := f.calls(t); len(calls) != 0 {
		t.Fatalf("invalid arguments ran the fake as %q", calls[0].Args)
	}
	f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","list"],"unknown":true}`)
	f.only(t)
}

func TestReportsTheChildsOutputAndExitCode(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stdout, stderr string
		exit                 string
		want                 string
	}{
		{"exit 3 after stdout and a stderr tail with no newline", "found: one\n", "two", "3", "found: one\ntwo\n[exit 3]"},
		{"exit 1 with output that ends its line", "", "dispatch: refused\n", "1", "dispatch: refused\n[exit 1]"},
		{"exit 0 with no output", "", "", "0", "[exit 0]"},
		{"exit 75", "outcome unknown\n", "", "75", "outcome unknown\n[exit 75]"},
	} {
		f := newFixture(t)
		f.setEnv(stdoutVar, row.stdout)
		f.setEnv(stderrVar, row.stderr)
		f.setEnv(exitVar, row.exit)
		text, isError := f.call(t, t.Context(), threadMeta(thread), `{"args":["artifact","check","INFRA-1"]}`)
		if isError || text != row.want {
			t.Errorf("%s: result = %q (isError %v); want %q, not an error", row.name, text, isError, row.want)
		}
	}
}

func TestSignalTimeoutAndCancellationReportExit2(t *testing.T) {
	t.Parallel()
	t.Run("stopped by a signal", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.setEnv(modeVar, "term")
		f.setEnv(stdoutVar, "partial")
		text, isError := f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","list"]}`)
		if want := "partial\ndispatch: stopped by SIGTERM\n[exit 2]"; isError || text != want {
			t.Errorf("result = %q (isError %v); want %q", text, isError, want)
		}
		f.only(t)
	})
	t.Run("past the timeout", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.setEnv(modeVar, "hang")
		f.runner.Timeout = 300 * time.Millisecond
		started := time.Now()
		text, isError := f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","list"]}`)
		if want := "dispatch: stopped by SIGKILL\n[exit 2]"; isError || text != want {
			t.Errorf("result = %q (isError %v); want %q", text, isError, want)
		}
		if took := time.Since(started); took > 30*time.Second {
			t.Errorf("the call took %v; want it to end soon after its 300ms timeout", took)
		}
		f.only(t)
	})
	t.Run("cancelled while it runs", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.setEnv(modeVar, "hang")
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		text, isError := f.call(t, ctx, threadMeta(thread), `{"args":["issue","list"]}`)
		if want := "dispatch: stopped by SIGKILL\n[exit 2]"; isError || text != want {
			t.Errorf("result = %q (isError %v); want %q", text, isError, want)
		}
		f.only(t)
	})
	t.Run("cancelled before it runs", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		text, isError := f.call(t, ctx, threadMeta(thread), `{"args":["issue","list"]}`)
		if want := "dispatch: the call was cancelled before its command ran\n[exit 2]"; !isError || text != want {
			t.Errorf("result = %q (isError %v); want the error %q", text, isError, want)
		}
		if calls := f.calls(t); len(calls) != 0 {
			t.Errorf("a cancelled call ran the fake")
		}
	})
	t.Run("a binary that cannot start", func(t *testing.T) {
		t.Parallel()
		f := newFixture(t)
		f.runner.Binary = filepath.Join(f.dir, "missing", "dispatch")
		text, isError := f.call(t, t.Context(), threadMeta(thread), `{"args":["issue","list"]}`)
		if prefix := "dispatch: could not run " + f.runner.Binary + ": "; isError || !strings.HasPrefix(text, prefix) || !strings.HasSuffix(text, "\n[exit 2]") {
			t.Errorf("result = %q (isError %v); want %q... ending [exit 2]", text, isError, prefix)
		}
	})
}

func TestDefaultTimeoutIsTodaysBound(t *testing.T) {
	t.Parallel()
	toolDeadline := 60 * time.Second
	askComparisonWait := 15*time.Second + 500*time.Millisecond
	writeRetryRunWithin := 10*time.Minute + 60*time.Second
	writeRetrySilence := 20 * time.Second
	if got, want := timeoutOf(Runner{}), 2*toolDeadline+askComparisonWait+writeRetryRunWithin+writeRetrySilence; got != want {
		t.Errorf("the default timeout = %v; want %v", got, want)
	}
	if got := timeoutOf(Runner{Timeout: 5 * time.Second}); got != 5*time.Second {
		t.Errorf("Timeout 5s gave %v", got)
	}
}
