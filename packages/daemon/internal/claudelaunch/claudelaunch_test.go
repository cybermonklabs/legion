package claudelaunch

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

var testPaths = Paths{Legion: "/opt/legion/bin/legion", Claude: "/usr/local/bin/claude", PluginDir: "/opt/legion/claude-envoy"}

// The agent command as words, which is what a pod's argv carries and what a pane's shell renders:
// the bridge around `claude -p` in stream-json both ways (--verbose, which stream-json output
// requires) re-emitting each user message it takes (--replay-user-messages), its thinking
// summarized so the pane and the Agents page are shown it (--thinking-display summarized), every
// permission granted, only the configured MCP server, the claude-envoy plugin and the role's own
// generated plugins — Legion's and each community package's under its own plugin name, each
// carrying the skills of the role's row — the session, and the system prompt as the path of the
// file the runtime wrote it to, never its text.
func TestArgv(t *testing.T) {
	session := "11111111-2222-4333-8444-555555555555"
	got := Argv(testPaths, Args{Role: claim.RoleTester, MCPConfig: "/state/claude-mcp.json", Session: session, PromptFile: "/state/system-prompt.md"})
	want := []string{
		"/opt/legion/bin/legion", "claude-bridge", "--", "/usr/local/bin/claude",
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--replay-user-messages",
		"--thinking-display", "summarized",
		"--permission-mode", "bypassPermissions",
		"--strict-mcp-config", "--mcp-config", "/state/claude-mcp.json",
		"--plugin-dir", "/opt/legion/claude-envoy",
		"--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/legion",
		"--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/superpowers",
		"--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/compound-engineering",
		"--session-id", session,
		"--append-system-prompt-file", "/state/system-prompt.md",
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("fresh:\n%q\nwant\n%q", got, want)
	}
	resumed := Argv(testPaths, Args{Role: claim.RoleTester, MCPConfig: "/state/claude-mcp.json", Session: session, Resume: true, PromptFile: "/state/system-prompt.md"})
	if at := slices.Index(resumed, "--resume"); at < 0 || at+1 == len(resumed) || resumed[at+1] != session || slices.Contains(resumed, "--session-id") {
		t.Errorf("resumed = %q, want --resume %s and no --session-id", resumed, session)
	}
}

// An older image loads only its Envoy root and Legion plugin, for built-in and
// deployment roles alike. All other bridge words stay the current launch's.
func TestLegacyArgv(t *testing.T) {
	t.Parallel()
	const session = "11111111-2222-4333-8444-555555555555"
	for _, role := range []claim.Role{claim.RoleTester, "custom-checker"} {
		for _, resume := range []bool{false, true} {
			for _, model := range []string{"", "checker-model"} {
				flag := "--session-id"
				if resume {
					flag = "--resume"
				}
				t.Run(string(role)+"/"+flag+"/"+model, func(t *testing.T) {
					got := LegacyArgv(testPaths, Args{
						Role: role, MCPConfig: "/state/claude-mcp.json", Session: session,
						Resume: resume, PromptFile: "/state/system-prompt.md", Model: model,
					})
					want := []string{
						"/opt/legion/bin/legion", "claude-bridge", "--", "/usr/local/bin/claude",
						"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
						"--replay-user-messages",
						"--thinking-display", "summarized",
						"--permission-mode", "bypassPermissions",
						"--strict-mcp-config", "--mcp-config", "/state/claude-mcp.json",
						"--plugin-dir", "/opt/legion/claude-envoy",
						"--plugin-dir", "/opt/legion/claude-envoy/legion",
					}
					if model != "" {
						want = append(want, "--model", model)
					}
					want = append(want, flag, session, "--append-system-prompt-file", "/state/system-prompt.md")
					if !slices.Equal(got, want) {
						t.Errorf("legacy argv = %q, want %q", got, want)
					}
				})
			}
		}
	}
}

// A role whose spec names a model runs it on Claude Code: the command names `--model <model>`.
func TestClaudeCodeRunsADeploymentRoleWithItsModel(t *testing.T) {
	got := Argv(testPaths, Args{Role: claim.RoleTester, MCPConfig: "/state/claude-mcp.json", Session: "11111111-2222-4333-8444-555555555555",
		PromptFile: "/state/system-prompt.md", Model: "checker-model"})
	if at := slices.Index(got, "--model"); at < 0 || at+1 == len(got) || got[at+1] != "checker-model" {
		t.Errorf("Argv with the model checker-model = %q, want it to hold --model checker-model", got)
	}
}

// A Claude Code worker's own environment, in order: its configuration directory, and Claude Code's
// scheduled prompts off. Its background tasks are not turned off, under any runtime: a task that
// finishes wakes a turn the bridge reports to the daemon.
func TestEnvironment(t *testing.T) {
	got := strings.Join(Environment("/state/claude/c"), " ")
	if got != "CLAUDE_CONFIG_DIR=/state/claude/c CLAUDE_CODE_DISABLE_CRON=1" {
		t.Errorf("Environment = %s", got)
	}
	if strings.Contains(got, "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS") {
		t.Errorf("Environment = %s, want nothing turning Claude Code's background tasks off", got)
	}
}

// The MCP document configures one server, under the key `legion`, which Claude Code puts in the
// name of each tool the server serves: the Legion tool is `mcp__legion__legion` only while both the
// server and the tool are `legion` (claude-envoy's legion-tool.ts names the tool). The key is read
// from the document's raw JSON and spelled here, not taken from MCPServer, so a change of that
// constant alone fails.
func TestMCPConfigNamesItsOneServerLegion(t *testing.T) {
	document, err := MCPConfig("/usr/local/bin/bun", "/opt/legion/claude-envoy", "/state/claude/c")
	if err != nil {
		t.Fatalf("MCPConfig: %v", err)
	}
	var config map[string]json.RawMessage
	if err := json.Unmarshal(document, &config); err != nil {
		t.Fatalf("MCPConfig = %s, which is no JSON object: %v", document, err)
	}
	var servers map[string]json.RawMessage
	if err := json.Unmarshal(config["mcpServers"], &servers); err != nil {
		t.Fatalf("MCPConfig = %s, whose mcpServers is no JSON object: %v", document, err)
	}
	if names := slices.Sorted(maps.Keys(servers)); !slices.Equal(names, []string{"legion"}) {
		t.Errorf("MCPConfig configures the servers %q, want the one server legion: %s", names, document)
	}
}

// A transcript is recognized by its shape alone, wherever its configuration directory is — a pod
// role's on the issue's volume and a tmux claim's under the daemon's state directory alike — and
// its session id is its name's. An Oh My Pi session file, a transcript name below another
// directory than a project's, and a project file named for no session id are none.
func TestTranscript(t *testing.T) {
	const id = "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"
	for _, file := range []string{
		"/legion/state/legion-legion-208-tester/claude/projects/--legion-workspaces-sjawhar-legion-legion-208--/" + id + ".jsonl",
		"/var/lib/legion/claude/legion-legion-legion-208-tester/projects/--cwd--/" + id + ".jsonl",
	} {
		if got, ok := Transcript(file); !ok || got != id {
			t.Errorf("Transcript(%s) = %q, %t; want %s", file, got, ok, id)
		}
	}
	for _, file := range []string{
		"/home/legion/.omp/agent/sessions/--legion-workspaces-sjawhar-legion-smoke-legion-208--/2026-09-23T12-00-00-000Z_0198.jsonl",
		"/state/claude/c/projects/--cwd--/2026-09-23T12-00-00-000Z_0198.jsonl",
		"/state/claude/c/projects/--cwd--/sub/" + id + ".jsonl",
		"/state/claude/c/projects/" + id + ".jsonl",
		"/state/claude/c/projects/--cwd--/" + id + ".jsonl.bak",
		"",
	} {
		if got, ok := Transcript(file); ok {
			t.Errorf("Transcript(%s) = %q, true; want no transcript", file, got)
		}
	}
}
