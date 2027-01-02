package claudelaunch

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claudebridge"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ompsessions"
)

var testPaths = Paths{Legion: "/opt/legion/bin/legion", Claude: "/usr/local/bin/claude", PluginDir: "/opt/legion/claude-envoy"}

func TestArgv(t *testing.T) {
	session := "11111111-2222-4333-8444-555555555555"
	got := Argv(testPaths, Args{Role: claim.RoleTester, MCPConfig: "/state/claude-mcp.json", Session: session, PromptFile: "/state/system-prompt.md"})
	want := []string{
		"/opt/legion/bin/legion", "claude-bridge", "--", "/usr/local/bin/claude",
		"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--replay-user-messages",
		"--thinking-display", "summarized",
		"--permission-mode", "bypassPermissions",
		"--system-prompt-snapshot", "off",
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

func TestArgvIsTheStartThatThePluginKnows(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile("../../../contracts/fixtures/claude-pane/argv.json")
	if err != nil {
		t.Fatal(err)
	}
	var starts struct {
		Fresh, Resumed        []string
		BridgeSessionVariable string
		SourcesSuffix         string
	}
	if err := json.Unmarshal(fixture, &starts); err != nil {
		t.Fatal(err)
	}
	if claudebridge.SessionVariable != starts.BridgeSessionVariable {
		t.Errorf("the bridge session variable = %q, want the fixture's %q", claudebridge.SessionVariable, starts.BridgeSessionVariable)
	}
	const transcript = "/state/claude/projects/-work/11111111-2222-4333-8444-555555555555.jsonl"
	if got, want := ompsessions.KeeperSourcesPath(transcript), strings.TrimSuffix(transcript, ".jsonl")+starts.SourcesSuffix; got != want {
		t.Errorf("the keeper's source path = %q, want the fixture's %q", got, want)
	}
	for _, start := range []struct {
		name   string
		resume bool
		want   []string
	}{{"fresh", false, starts.Fresh}, {"resumed", true, starts.Resumed}} {
		got := Argv(testPaths, Args{Role: claim.RoleTester, MCPConfig: "/state/claude-mcp.json", Resume: start.resume,
			Session: "11111111-2222-4333-8444-555555555555", PromptFile: "/state/system-prompt.md", Model: "checker-model"})
		if at := slices.Index(got, "--"); !slices.Equal(got[at+1:], start.want) {
			t.Errorf("a %s pane starts Claude Code with %q, want the fixture's %q", start.name, got[at+1:], start.want)
		}
	}
}

func TestLegacyArgv(t *testing.T) {
	t.Parallel()
	const session = "11111111-2222-4333-8444-555555555555"
	for _, resume := range []bool{false, true} {
		for _, model := range []string{"", "checker-model"} {
			flag := "--session-id"
			if resume {
				flag = "--resume"
			}
			t.Run(flag+"/"+model, func(t *testing.T) {
				_, legacy := Layouts(testPaths, Args{
					Role: claim.RoleTester, MCPConfig: "/state/claude-mcp.json", Session: session,
					Resume: resume, PromptFile: "/state/system-prompt.md", Model: model,
				})
				got := legacy.Argv
				want := []string{
					"/opt/legion/bin/legion", "claude-bridge", "--", "/usr/local/bin/claude",
					"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
					"--replay-user-messages",
					"--thinking-display", "summarized",
					"--permission-mode", "bypassPermissions",
					"--system-prompt-snapshot", "off",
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

func TestClaudeCodeRunsTheModelItsSpecNames(t *testing.T) {
	got := Argv(testPaths, Args{Role: claim.RoleTester, MCPConfig: "/state/claude-mcp.json", Session: "11111111-2222-4333-8444-555555555555",
		PromptFile: "/state/system-prompt.md", Model: "checker-model"})
	if at := slices.Index(got, "--model"); at < 0 || at+1 == len(got) || got[at+1] != "checker-model" {
		t.Errorf("Argv with the model checker-model = %q, want it to hold --model checker-model", got)
	}
}

func TestEnvironment(t *testing.T) {
	got := strings.Join(Environment("/state/claude/c"), " ")
	if got != "CLAUDE_CONFIG_DIR=/state/claude/c CLAUDE_CODE_DISABLE_CRON=1" {
		t.Errorf("Environment = %s", got)
	}
	if strings.Contains(got, "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS") {
		t.Errorf("Environment = %s, want nothing turning Claude Code's background tasks off", got)
	}
}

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

func TestTheTranscriptOfARunLiesInTheFolderOfItsDirectory(t *testing.T) {
	t.Parallel()
	const id = "9f1c2d3e-4a5b-4c6d-8e7f-0a1b2c3d4e5f"
	got := TranscriptPath("/legion/scratch/state/tester/claude/", "/legion/workspaces/acme_co/widget.js/ACME-208", id)
	if want := "/legion/scratch/state/tester/claude/projects/-legion-workspaces-acme-co-widget-js-ACME-208/" + id + ".jsonl"; got != want {
		t.Errorf("the transcript of a run in the workspace lies at %q, want %q", got, want)
	}
	if session, err := ResumeSession("/legion/scratch/state/tester/claude", got); err != nil || session != id {
		t.Errorf("the resume of %s = %q, %v; want the session %s", got, session, err, id)
	}
}

func TestResolvedFollowsTheLinksOfADirectoryItCanRead(t *testing.T) {
	t.Parallel()
	real, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(real, "missing")
	for _, tc := range []struct{ name, directory, want string }{
		{"a link", link, real},
		{"a directory with no link", real, real},
		{"a directory that is not there", missing, missing},
	} {
		if got := Resolved(tc.directory); got != tc.want {
			t.Errorf("%s: Resolved(%s) = %q, want %q", tc.name, tc.directory, got, tc.want)
		}
	}
}

func TestATranscriptHoldsAConversationOnceItHasALineThatClaudeCodeResumes(t *testing.T) {
	t.Parallel()
	const (
		queued     = `{"type":"queue-operation","operation":"enqueue"}` + "\n"
		user       = `{"type":"user","message":{"role":"user"}}` + "\n"
		assistant  = `{"type":"assistant","message":{"role":"assistant"}}` + "\n"
		attachment = `{"type":"attachment","attachment":{"type":"queued_command"}}` + "\n"
		system     = `{"type":"system","subtype":"compact_boundary"}` + "\n"
		toSubagent = `{"type":"user","isSidechain":true,"message":{"role":"user"}}` + "\n"
	)
	for name, tc := range map[string]struct {
		lines string
		want  bool
	}{
		"no line":                                      {"", false},
		"a message of the user":                        {queued + user, true},
		"a message with no end of line":                {strings.TrimSuffix(user, "\n"), true},
		"a message cut off":                            {queued + user[:20], false},
		"an answer after a line, no JSON":              {"x\n" + assistant, true},
		"a message with no person behind":              {`{"type":"user","isMeta":true,"message":{"role":"user"}}` + "\n", true},
		"a message that joined a turn":                 {attachment, true},
		"the start of a compacted history":             {system, true},
		"an attachment of a subagent":                  {`{"type":"attachment","isSidechain":true}` + "\n", false},
		"a message to a subagent":                      {toSubagent, false},
		"a message to a subagent, and one of the user": {toSubagent + user, true},
		"a message to a subagent, and an attachment":   {toSubagent + attachment, false},
		"an attachment, and a message to a subagent":   {attachment + toSubagent, false},
		"lines that Claude Code keeps for itself": {queued + `{"type":"cost-state"}` + "\n" + `{"type":"mode"}` + "\n" + `{"type":"summary"}` + "\n" +
			`{"type":"file-history-snapshot"}` + "\n" + `{"type":"last-prompt"}` + "\n", false},
	} {
		if got, err := HoldsConversation(strings.NewReader(tc.lines)); err != nil || got != tc.want {
			t.Errorf("%s: HoldsConversation = %t, %v; want %t", name, got, err, tc.want)
		}
	}
	if _, err := HoldsConversation(iotest.ErrReader(io.ErrUnexpectedEOF)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("HoldsConversation of a transcript that cannot be read = %v, want the error of the read", err)
	}
}
