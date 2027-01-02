package tmux

import (
	"cmp"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var testClaude = ClaudeLaunch{Binary: "/opt/claude/bin/claude", PluginDir: "/opt/legion/claude-envoy", Bun: "/opt/bun/bin/bun"}

func TestClaudeResumeSession(t *testing.T) {
	t.Parallel()
	dir := "/state/claude/legion-acme-acme-7-implementer"
	id := "11111111-2222-4333-8444-555555555555"
	got, err := claudelaunch.ResumeSession(dir, filepath.Join(dir, "projects", "-state-workspaces-acme-7", id+".jsonl"))
	if err != nil || got != id {
		t.Errorf("claudelaunch.ResumeSession = %q, %v", got, err)
	}
	for file, want := range map[string]string{
		"/state/trees/x/.omp/2026-10-18T00-00-00Z_" + id + ".jsonl":   "is not a Claude Code transcript",
		filepath.Join(dir, "projects", "p", "sub", id+".jsonl"):       "is not a Claude Code transcript",
		filepath.Join(dir, "projects", "p", "not-a-session.jsonl"):    "is not named for a Claude Code session id",
		filepath.Join(dir, "projects", "p", id+".jsonl.bak"):          "is not named for a Claude Code session id",
		filepath.Join(dir, "projects", "..", "projects", id+".jsonl"): "is not a Claude Code transcript",
	} {
		if _, err := claudelaunch.ResumeSession(dir, file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("claudelaunch.ResumeSession(%s) = %v, want %q", file, err, want)
		}
	}
}

func TestNewSessionIDIsAVersion4UUID(t *testing.T) {
	t.Parallel()
	uuid := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	seen := map[string]bool{}
	for range 100 {
		id := claudelaunch.NewSessionID()
		if !uuid.MatchString(id) || seen[id] {
			t.Fatalf("newSessionID = %q", id)
		}
		seen[id] = true
	}
}

func TestTheOrderOfAClaudeCodePane(t *testing.T) {
	t.Parallel()
	const conversation = "11111111-2222-4333-8444-555555555555"
	state := t.TempDir()
	prompt := filepath.Join(state, "role.md")
	spec := testSpec()
	spec.Backend, spec.AgentProgram, spec.Model = runtime.BackendClaude, shimwire.AgentProgramClaudeCode, "checker-model"
	configDir := ClaudeConfigDir(state, spec.Claim)
	if want := filepath.Join(state, "claude", string(spec.Claim)); configDir != want {
		t.Fatalf("ClaudeConfigDir = %s, want %s", configDir, want)
	}
	launch := testClaude
	launch.Adapter, launch.SkillInstaller = []string{"/opt/adapter"}, "/opt/installer"
	for _, tc := range []struct{ name, file, id, want, refusal string }{
		{name: "a new conversation"},
		{name: "a conversation that is named", id: conversation, want: conversation},
		{name: "a recorded transcript", file: filepath.Join(configDir, "projects", "-work", conversation+".jsonl"), want: conversation},
		{name: "a session of Oh My Pi", file: "/state/trees/x/.omp/session.jsonl", refusal: "not a Claude Code transcript under"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := spec
			spec.ResumeSession, spec.ResumeSessionFile = tc.id, tc.file
			start, err := claudeLauncher{launch: launch}.agentRun(spec, Host{StateDir: state}, paneRun{promptFile: prompt, workDir: "/work", providerEnvDir: "/keys"})
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.file) || !strings.Contains(err.Error(), tc.refusal) {
					t.Fatalf("the order is %+v (%v), want a refusal that names %s", start, err, tc.file)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := shimwire.LauncherAgentOrder{
				Program: shimwire.AgentProgramClaudeCode, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(cmp.Or(spec.ServesAs, spec.Role)),
				Directory: "/work", Conversation: tc.want, Executable: testClaude.Binary, Model: "checker-model", RoleTextFile: prompt,
				PluginDirs: []string{testClaude.PluginDir}, SkillInstaller: "/opt/installer", ProviderEnvDir: "/keys", NewTries: start.Agent.NewTries,
				ToolServers: []shimwire.LauncherToolServer{{Name: claudelaunch.MCPServer, Command: testClaude.Bun,
					Args: []string{"/opt/legion/claude-envoy/dist/envoy-channel.js"}, Env: map[string]string{"CLAUDE_PLUGIN_DATA": filepath.Join(configDir, "envoy-plugin-data")}}},
			}
			if !reflect.DeepEqual(*start.Agent, want) || start.Agent.NewTries == 0 {
				t.Errorf("the order is %+v, want %+v", *start.Agent, want)
			}
			environment := []string{"CLAUDE_CONFIG_DIR=" + configDir, "CLAUDE_CODE_DISABLE_CRON=1", "XDG_STATE_HOME=" + configDir,
				shimwire.ProcessKeyFileVariable + "=" + filepath.Join(configDir, processKeyFile)}
			if !slices.Equal(start.Env, environment) || !slices.Equal(start.Argv, launch.Adapter) {
				t.Errorf("the launcher runs %q with %q, want %q with %q, which leaves Claude Code's background tasks on", start.Argv, start.Env, launch.Adapter, environment)
			}
			if err := start.Validate(); err != nil {
				t.Errorf("the launcher refuses the order: %v", err)
			}
		})
	}
}

func TestTheDirectoryOfClaudeCodeUnderAPaneUserIsNoSymlink(t *testing.T) {
	t.Parallel()
	state, daemons := t.TempDir(), t.TempDir()
	spec := testSpec()
	if err := os.MkdirAll(ClaudeConfigRoot(state), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(daemons, ClaudeConfigDir(state, spec.Claim)); err != nil {
		t.Fatal(err)
	}
	if _, err := makeClaudeConfigDir(state, spec.Claim, paneuser.ModesFor(thisAccount(t))); err == nil || !strings.Contains(err.Error(), "is a symlink") {
		t.Errorf("the directory of a claim behind a symlink = %v, want it refused as a symlink", err)
	}
	if written, err := os.ReadDir(daemons); err != nil || len(written) != 0 {
		t.Errorf("where the symlink leads are %v (%v), want nothing", written, err)
	}
}
