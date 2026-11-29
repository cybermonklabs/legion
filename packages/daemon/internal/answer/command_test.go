package answer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

// commandEngine is an engine built over a routes file and an environment that carries every
// variable an answer's Oh My Pi must not get, for the tests that only read what it would start.
func commandEngine(t *testing.T) (*Engine, string) {
	t.Helper()
	dir := t.TempDir()
	routes := filepath.Join(dir, "agents-models.yml")
	writeFile(t, routes, agentRoutes(anthropicMessages, "http://127.0.0.1:9/agents"))
	engineDir := filepath.Join(dir, "engine")
	e, err := New(Config{
		OMP: HostOMP{Invocation: "/opt/omp/bin/omp", Release: "omp/18.18.6"}, Dir: engineDir, Start: procgroup.NoReaper,
		Answers: config.Answers{
			RoutesFile: routes,
			Providers: map[config.AnswerProvider]config.AnswerEndpoint{
				"anthropic": {BaseURL: "https://gateway.example/anthropic", Credential: config.AnswerCredential{File: filepath.Join(dir, "key")}},
			},
			Bounds: config.AnswerBounds{Answer: time.Minute, ModelCalls: 8, OutputTokens: 4000},
		},
		Environ: []string{
			"PATH=/usr/local/bin:/usr/bin:/bin", "TMPDIR=/tmp/daemon", "LANG=C.UTF-8", "HTTPS_PROXY=http://proxy.example:3128",
			"HOME=/home/legion", "OMP_PROFILE=legion", "PI_PROFILE=legion", "XDG_CONFIG_HOME=/home/legion/.config",
			"XDG_DATA_HOME=/home/legion/.local/share", "PI_CONFIG_FILES=/etc/legion/overlay.yml", "PI_CODING_AGENT_DIR=/home/legion/.omp/agent",
			"OMP_SESSION_STORAGE=file", "LEGION_DAEMON_SECRET=hush", "OTEL_EXPORTER_OTLP_ENDPOINT=http://otel.example",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return e, engineDir
}

// TestAnswerCommandForEachStore builds an answer's Oh My Pi for a files store and for a database
// store: `--mode rpc --resume <the full session id>`, the store, every off flag and no --model,
// --max-cost or --max-time; OMP_SESSION_EXCLUSIVE=1, the engine's own home and agent directory, an
// empty working directory, and an environment of the engine's listed names alone, with no
// OMP_PROFILE, PI_PROFILE, XDG_* or PI_CONFIG_FILES and nothing else of the daemon's. The agent
// directory's settings load no project's MCP servers (mcp.enableProjectConfig false).
func TestAnswerCommandForEachStore(t *testing.T) {
	e, engineDir := commandEngine(t)
	raw, err := os.ReadFile(filepath.Join(engineDir, "home", ".omp", "agent", "config.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var settings struct {
		MCP struct {
			EnableProjectConfig *bool `yaml:"enableProjectConfig"`
		} `yaml:"mcp"`
	}
	if err := yaml.Unmarshal(raw, &settings); err != nil {
		t.Fatal(err)
	}
	if enabled := settings.MCP.EnableProjectConfig; enabled == nil || *enabled {
		t.Errorf("the agent directory's config.yml does not set mcp.enableProjectConfig false:\n%s", raw)
	}
	const session = "01a22637-d184-752b-8683-7fca0ee608ad"
	for _, tc := range []struct {
		name      string
		store     Store
		storeArgs []string
		storeEnv  []string
	}{
		{name: "files", store: Store{SessionDir: "/state/sessions/INFRA-7"}, storeArgs: []string{"--session-dir", "/state/sessions/INFRA-7"}},
		{name: "database", store: Store{DSNFile: "/run/secrets/session-dsn"},
			storeEnv: []string{"OMP_SESSION_SQL_CREATE_TABLE=0", "OMP_SESSION_SQL_DSN_FILE=/run/secrets/session-dsn", "OMP_SESSION_STORAGE=sql"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := Request{Agent: Agent{Session: session}, Store: tc.store}
			work, err := e.workDir()
			if err != nil {
				t.Fatal(err)
			}
			if entries, err := os.ReadDir(work); err != nil || len(entries) != 0 || !strings.HasPrefix(work, filepath.Join(engineDir, "work")+"/") {
				t.Fatalf("working directory %s: %v %v; want a new empty directory under the engine's", work, entries, err)
			}
			p := e.process(req, work, map[config.AnswerProvider]string{"anthropic": "the-key"})
			want := append([]string{"--mode", "rpc", "--resume", session}, tc.storeArgs...)
			want = append(want, "--no-tools", "--no-skills", "--no-rules", "--no-context-files", "--no-extensions", "--no-lsp")
			if !slices.Equal(p.args, want) {
				t.Errorf("args = %q\nwant %q", p.args, want)
			}
			for _, flag := range []string{"--model", "--max-cost", "--max-time", "--session-dir"} {
				if slices.Contains(p.args, flag) && (flag != "--session-dir" || tc.store.SessionDir == "") {
					t.Errorf("args carry %s: %q", flag, p.args)
				}
			}
			if p.dir != work {
				t.Errorf("working directory = %q; want %q", p.dir, work)
			}
			wantEnv := append([]string{
				"AWS_EC2_METADATA_DISABLED=true", "HOME=" + filepath.Join(engineDir, "home"), "HTTPS_PROXY=http://proxy.example:3128",
				"LANG=C.UTF-8", "LEGION_ANSWER_KEY_ANTHROPIC=the-key", "OMP_SESSION_EXCLUSIVE=1", "PATH=/usr/local/bin:/usr/bin:/bin",
				"PI_CODING_AGENT_DIR=" + filepath.Join(engineDir, "home", ".omp", "agent"), "TMPDIR=/tmp/daemon",
			}, tc.storeEnv...)
			slices.Sort(wantEnv)
			if !slices.Equal(p.env, wantEnv) {
				t.Errorf("env = %q\nwant %q", p.env, wantEnv)
			}
			for _, entry := range p.env {
				name, _, _ := strings.Cut(entry, "=")
				if name == "OMP_PROFILE" || name == "PI_PROFILE" || name == "PI_CONFIG_FILES" || strings.HasPrefix(name, "XDG_") {
					t.Errorf("env carries %s", entry)
				}
			}
			path, args := e.launch(p)
			if path != "/bin/sh" || !slices.Equal(args[:3], []string{"-c", `exec /opt/omp/bin/omp "$@"`, "omp"}) || !slices.Equal(args[3:], p.args) {
				t.Errorf("launch = %s %q; want the host's launch fragment under /bin/sh with the arguments untouched", path, args)
			}
		})
	}
}

// TestAnswerWritesTheRoutes reads the routes the engine writes into its own agent directory from
// the agents' routes file: the provider answers.providers names and no other, with answers'
// base URL and the key's variable in place of the agents' endpoint, key and key header, each model
// limited to the output_tokens bound, and no key in the file.
func TestAnswerWritesTheRoutes(t *testing.T) {
	_, engineDir := commandEngine(t)
	path := filepath.Join(engineDir, "home", ".omp", "agent", "models.yml")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("routes mode = %v; want 0600", info.Mode().Perm())
	}
	for _, dir := range []string{engineDir, filepath.Join(engineDir, "home"), filepath.Join(engineDir, "work")} {
		if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v %v; want a 0700 directory", dir, info, err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var routes struct {
		Providers map[string]struct {
			BaseURL string            `yaml:"baseUrl"`
			APIKey  string            `yaml:"apiKey"`
			API     string            `yaml:"api"`
			Headers map[string]string `yaml:"headers"`
			Models  []map[string]any  `yaml:"models"`
		} `yaml:"providers"`
	}
	if err := yaml.Unmarshal(raw, &routes); err != nil {
		t.Fatal(err)
	}
	if len(routes.Providers) != 1 {
		t.Fatalf("routes name providers %v; want anthropic alone:\n%s", routes.Providers, raw)
	}
	route := routes.Providers["anthropic"]
	if route.BaseURL != "https://gateway.example/anthropic" || route.APIKey != "LEGION_ANSWER_KEY_ANTHROPIC" || route.API != "anthropic-messages" {
		t.Errorf("anthropic's route = %+v", route)
	}
	if route.Headers["X-Api-Key"] != "LEGION_ANSWER_KEY_ANTHROPIC" || route.Headers["X-Team"] != "legion" {
		t.Errorf("anthropic's headers = %v; want the key header on the engine's variable and the rest kept", route.Headers)
	}
	if len(route.Models) != 1 || route.Models[0]["maxTokens"] != 4000 || route.Models[0]["omitMaxOutputTokens"] != nil {
		t.Errorf("anthropic's models = %v; want maxTokens 4000 and no omitMaxOutputTokens", route.Models)
	}
	if strings.Contains(string(raw), "agents-own-key") || strings.Contains(string(raw), "elsewhere") {
		t.Errorf("the routes keep the agents' key or a provider answers does not name:\n%s", raw)
	}
}

// TestAnswerRunsThePinnedOMPOnAFilesStoreSession runs the pinned Oh My Pi with the engine's command
// on a files-store session the agent's own Oh My Pi made: the model request carries the agent's
// conversation, the one process resuming the session runs in the engine's empty working directory
// under the environment the engine built, the session keeps its one file, the answer is the
// stand-in's reply, and the process has ended. The agent's own working directory is removed first,
// as it is absent from a Kubernetes daemon's host: Oh My Pi resumes into a session's recorded
// working directory whenever it can enter it, and into its launch directory only otherwise
// (session-manager.ts at the pin, SessionManager's open).
func TestAnswerRunsThePinnedOMPOnAFilesStoreSession(t *testing.T) {
	r := newRig(t, anthropicMessages)
	if err := os.RemoveAll(filepath.Join(r.dir, "agent-work")); err != nil {
		t.Fatal(err)
	}
	before := len(r.stand.requests())
	var observed []string
	observe := func() {
		pids := processesResuming(t, r.session)
		if len(pids) != 1 {
			observed = append(observed, fmt.Sprintf("%d processes resume the session: %v", len(pids), pids))
			return
		}
		proc := filepath.Join("/proc", strconv.Itoa(pids[0]))
		cwd, err := os.Readlink(filepath.Join(proc, "cwd"))
		entries, _ := os.ReadDir(cwd)
		if err != nil || !strings.HasPrefix(cwd, filepath.Join(r.dir, "engine", "work")+"/answer-") || len(entries) != 0 {
			observed = append(observed, fmt.Sprintf("the process runs in %q (%v), holding %v", cwd, err, entries))
		}
		environ, err := os.ReadFile(filepath.Join(proc, "environ"))
		if err != nil {
			observed = append(observed, err.Error())
			return
		}
		for _, entry := range strings.Split(string(environ), "\x00") {
			if name, _, _ := strings.Cut(entry, "="); name == "OMP_PROFILE" || name == "PI_PROFILE" || name == "PI_CONFIG_FILES" || strings.HasPrefix(name, "XDG_") {
				observed = append(observed, "the process's environment carries "+entry)
			}
		}
		if !slices.Contains(strings.Split(string(environ), "\x00"), "OMP_SESSION_EXCLUSIVE=1") {
			observed = append(observed, "the process's environment lacks OMP_SESSION_EXCLUSIVE=1")
		}
	}
	r.stand.then(step{during: observe, body: anthropicMessages.calls(standInUsage, toolUse{id: "call_r", name: "reply", input: `{"kind":"answered","text":"The code word is plum.","needs":""}`})})
	reply := r.answer(r.request())
	if reply.Fault != "" || reply.Text != "The code word is plum." || reply.Model != "anthropic/claude-sonnet-5-5" {
		t.Fatalf("reply = %+v", reply)
	}
	requests := r.stand.requests()[before:]
	if len(requests) != 1 {
		t.Fatalf("the stand-in got %d model requests for the answer; want 1", len(requests))
	}
	body := requests[0].body
	if !holds(body, "Remember this: the code word is plum.") || !holds(body, "Noted: the code word is plum.") {
		t.Errorf("the answer's request does not carry the agent's conversation:\n%.3000s", body)
	}
	if entries, err := os.ReadDir(filepath.Join(r.dir, "engine", "work")); err != nil || len(entries) != 0 {
		t.Errorf("the engine's work directory after the answer holds %v (%v); want the answer's directory removed", entries, err)
	}
	if len(observed) > 0 {
		t.Errorf("during the answer: %q", observed)
	}
	if files := testbin.SessionFiles(t, r.sessions); len(files) != 1 || !strings.Contains(files[0], r.session) {
		t.Errorf("session files = %v; want the agent's one session, %s", files, r.session)
	}
	if running := processesResuming(t, r.session); len(running) > 0 {
		t.Errorf("Oh My Pi processes still resume the session after the answer: %v", running)
	}
}

// TestHostCheck refuses, with the reason, a host whose Oh My Pi is missing or whose `--version`
// release is not the agents' release, and accepts one whose release is the same.
func TestHostCheck(t *testing.T) {
	ctx := context.Background()
	omp := testbin.OMP(t)
	dir := t.TempDir()
	older := filepath.Join(dir, "omp-older")
	writeFile(t, older, "#!/bin/sh\necho 'omp/18.18.5'\n")
	spaced := filepath.Join(dir, "omp-spaced")
	writeFile(t, spaced, "#!/bin/sh\nprintf '\\nomp 18.18.6  (fork)\\nmore\\n'\n")
	for _, script := range []string{older, spaced} {
		if err := os.Chmod(script, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	env := func(ompPath string) func(string) string {
		return envOf(map[string]string{"LEGION_OMP_PATH": ompPath, "PATH": "/usr/bin:/bin", "HOME": dir})
	}
	refusals := []struct {
		name, invocation, ompPath, agents, reason string
	}{
		{name: "no omp named", agents: "omp/18.18.6", reason: "omp_invocation is not set"},
		{name: "omp missing", ompPath: filepath.Join(dir, "absent"), agents: "omp/18.18.6", reason: "LEGION_OMP_PATH is not an executable"},
		{name: "another release", ompPath: older, agents: "omp/18.18.6", reason: "runs Oh My Pi omp/18.18.5"},
		{name: "agents' release unknown", ompPath: omp, agents: "unread", reason: "the agents' Oh My Pi release is unknown"},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			host, err := CheckHost(ctx, tc.invocation, env(tc.ompPath), procgroup.NoReaper, tc.agents)
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Fatalf("CheckHost = %+v, %v; want a refusal naming %q", host, err, tc.reason)
			}
		})
	}
	t.Run("the agents' release", func(t *testing.T) {
		host, err := CheckHost(ctx, "", env(omp), procgroup.NoReaper, "omp/18.18.6")
		if err != nil {
			t.Fatal(err)
		}
		if host.Release != "omp/18.18.6" || !strings.Contains(host.Invocation, "omp") {
			t.Errorf("host = %+v", host)
		}
	})
	t.Run("the agents' release in the probe's form", func(t *testing.T) {
		if _, err := CheckHost(ctx, "", env(spaced), procgroup.NoReaper, "omp_18.18.6_(fork)"); err != nil {
			t.Fatal(err)
		}
	})
}
