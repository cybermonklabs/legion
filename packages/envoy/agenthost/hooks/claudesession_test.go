package hooks

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const launchTestID = "af5e1839-1f85-4729-a9bb-0c9c30d83786"

func launchArgv(words ...string) *processArguments {
	return &processArguments{argv: append([]string{"claude"}, words...), isArgv: true}
}

func launchLine(words ...string) *processArguments {
	return &processArguments{line: strings.Join(append([]string{"claude"}, words...), " ")}
}

var launchPaneFresh = []string{"/usr/local/bin/claude", "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--replay-user-messages", "--thinking-display", "summarized", "--permission-mode", "bypassPermissions", "--system-prompt-snapshot", "off", "--strict-mcp-config", "--mcp-config", "/state/claude-mcp.json", "--plugin-dir", "/opt/legion/claude-envoy", "--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/legion", "--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/superpowers", "--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/compound-engineering", "--model", "checker-model", "--session-id", "11111111-2222-4333-8444-555555555555", "--append-system-prompt-file", "/state/system-prompt.md"}

var launchPaneResumed = []string{"/usr/local/bin/claude", "-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose", "--replay-user-messages", "--thinking-display", "summarized", "--permission-mode", "bypassPermissions", "--system-prompt-snapshot", "off", "--strict-mcp-config", "--mcp-config", "/state/claude-mcp.json", "--plugin-dir", "/opt/legion/claude-envoy", "--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/legion", "--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/superpowers", "--plugin-dir", "/opt/legion/claude-envoy/legion/roles/tester/compound-engineering", "--model", "checker-model", "--resume", "11111111-2222-4333-8444-555555555555", "--append-system-prompt-file", "/state/system-prompt.md"}

func TestOpensNoConversation(t *testing.T) {
	rows := []struct {
		name       string
		words      []string
		argv, line bool
	}{
		{"no option", nil, true, true},
		{"a prompt", []string{"fix the build"}, true, true},
		{"a harmless option", []string{"--verbose", "go on"}, true, true},
		{"an option with its value", []string{"--model", "opus", "--settings=/work/settings.json"}, true, true},
		{"joined short options", []string{"-pd", "go on"}, true, true},
		{"a value joined to a short option", []string{"-nreview"}, true, true},
		{"a release's new option", []string{"--carry-over"}, false, false},
		{"a new short option", []string{"-pz"}, false, false},
		{"a value given to an option that takes none", []string{"--verbose=1"}, false, false},
		{"a prompt with a word that begins with a dash", []string{"why does --resume fail"}, true, false},
		{"a prompt with a dash", []string{"fix it - now"}, true, false},
		{"a value that begins with a dash", []string{"--append-system-prompt", "--resume"}, true, false},
		{"a prompt after --", []string{"-p", "--", "--resume"}, true, false},
		{"--resume id", []string{"--resume", launchTestID}, false, false},
		{"--resume=id", []string{"--resume=" + launchTestID}, false, false},
		{"-r id", []string{"-r", launchTestID}, false, false},
		{"-rid", []string{"-r" + launchTestID}, false, false},
		{"-pc", []string{"-pc"}, false, false},
		{"-pr id", []string{"-pr", launchTestID}, false, false},
		{"--continue", []string{"--continue"}, false, false},
		{"--from-pr", []string{"--from-pr", "7"}, false, false},
		{"--teleport", []string{"--teleport"}, false, false},
		{"messages of its client", []string{"-p", "--input-format", "stream-json"}, false, false},
	}
	for _, row := range rows {
		if got := opensNoConversation(launchArgv(row.words...), false); got != row.argv {
			t.Errorf("%s (argv): got %v, want %v", row.name, got, row.argv)
		}
		if got := opensNoConversation(launchLine(row.words...), false); got != row.line {
			t.Errorf("%s (line): got %v, want %v", row.name, got, row.line)
		}
	}
}

func TestLaunchPane(t *testing.T) {
	fresh := &processArguments{argv: launchPaneFresh, isArgv: true}
	resumed := &processArguments{argv: launchPaneResumed, isArgv: true}
	if !opensNoConversation(fresh, true) || opensNoConversation(fresh, false) {
		t.Error("a pane's fresh start opens no conversation only in its pane")
	}
	if opensNoConversation(resumed, true) {
		t.Error("a pane's resumed start opens a conversation")
	}
	if !addsOnlyItsOwnWords(resumed, true) || addsOnlyItsOwnWords(resumed, false) {
		t.Error("a pane's resumed start adds only its own words only in its pane")
	}
}

func TestLaunchUnreadable(t *testing.T) {
	if opensNoConversation(nil, false) {
		t.Error("no arguments prove nothing")
	}
	if opensNoConversation(&processArguments{argv: []string{""}, isArgv: true}, false) {
		t.Error("an empty argv[0] proves nothing")
	}
	if opensNoConversation(&processArguments{line: ""}, false) {
		t.Error("an empty ps line proves nothing")
	}
	line := "claude " + strings.Repeat("x", 4095-len("claude "))
	if opensNoConversation(&processArguments{line: line}, false) {
		t.Error("a ps line of 4095 characters may be cut off")
	}
	if !opensNoConversation(&processArguments{line: line[1:]}, false) {
		t.Error("a ps line of 4094 characters is whole")
	}
}

func TestForkedConversation(t *testing.T) {
	id := launchTestID
	rows := []struct {
		name  string
		words []string
		named string
	}{
		{"--resume id", []string{"--resume", id, "--fork-session"}, id},
		{"--resume=id", []string{"--fork-session", "--resume=" + id}, id},
		{"-r id", []string{"-r", id, "--fork-session"}, id},
		{"-rid", []string{"-pr" + id, "--fork-session", "go on"}, id},
		{"no --fork-session", []string{"--resume", id}, ""},
		{"no session", []string{"--resume", "--fork-session"}, ""},
		{"two sessions", []string{"--resume", id, "-r", id, "--fork-session"}, ""},
		{"--continue beside it", []string{"-c", "--resume", id, "--fork-session"}, ""},
		{"an option that nobody knows", []string{"--carry-over", "--resume", id, "--fork-session"}, ""},
		{"its session in the prompt", []string{"--continue", "--fork-session", "--resume " + id}, ""},
		{"its session in a value", []string{"--fork-session", "--system-prompt", "-r", id}, ""},
	}
	for _, row := range rows {
		got := ""
		if named := forkedConversation(launchArgv(row.words...)); named != nil {
			got = *named
		}
		if got != row.named {
			t.Errorf("%s: got %q, want %q", row.name, got, row.named)
		}
		if forkedConversation(launchLine(row.words...)) != nil {
			t.Errorf("%s: a ps line names no session", row.name)
		}
	}
}

func TestAddsOnlyItsOwnWords(t *testing.T) {
	rows := []struct {
		name       string
		words      []string
		argv, line bool
	}{
		{"a session's id", []string{"--resume", launchTestID}, true, true},
		{"the last session", []string{"-c"}, true, true},
		{"a transcript file", []string{"--resume", "/work/copy.jsonl"}, false, false},
		{"a transcript file, joined", []string{"--resume=/work/copy.jsonl"}, false, false},
		{"a transcript file that it forks", []string{"--fork-session", "-r", "/work/copy.jsonl"}, true, false},
		{"a transcript file and a prompt that names --fork-session", []string{"--resume", "/work/copy.jsonl", "-p", "explain --fork-session"}, false, false},
		{"an option that nobody knows", []string{"--resume", launchTestID, "--carry-over"}, false, false},
	}
	for _, row := range rows {
		if got := addsOnlyItsOwnWords(launchArgv(row.words...), false); got != row.argv {
			t.Errorf("%s (argv): got %v, want %v", row.name, got, row.argv)
		}
		if got := addsOnlyItsOwnWords(launchLine(row.words...), false); got != row.line {
			t.Errorf("%s (line): got %v, want %v", row.name, got, row.line)
		}
	}
}

func noProcRun(t *testing.T) *Invocation {
	t.Helper()
	process := &Process{ProcRoot: filepath.Join(t.TempDir(), "no-proc")}
	process.fill()
	return &Invocation{Process: process, Host: Claude}
}

func TestServedBeforeWithoutProc(t *testing.T) {
	run := noProcRun(t)
	file := filepath.Join(t.TempDir(), "sessions", "1", "session-id")
	if got := run.servedBefore(file, os.Getpid()); got.kind != servedNothing {
		t.Errorf("no handoff file served nothing: got %+v", got)
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("s-0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := run.servedBefore(file, os.Getpid()); got.kind != servedUnknown {
		t.Errorf("with no /proc the parent's start is unknown, so what it served is unknown: got %+v", got)
	}
}

func TestCommandLineWithoutProc(t *testing.T) {
	run := noProcRun(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := run.commandLine(ctx, os.Getpid())
	if args == nil {
		t.Fatal("with no /proc, ps gives the command line")
	}
	if args.isArgv || !strings.Contains(args.line, filepath.Base(os.Args[0])) {
		t.Errorf("ps gives one line that names the program: %+v", args)
	}
	if run.commandLine(ctx, 1<<30) != nil {
		t.Error("a process that does not exist has no command line")
	}
}
