// Package claudeacp is what the worker's shim needs to run Claude Code under the Agent Client
// Protocol: the step before the adapter starts, and the settings that differ from Claude Code's
// own. The shim speaks ACP through packages/envoy/acpclient, which knows no agent program; this
// package holds what is Claude Code's alone.
//
// The step before the start exists because the adapter chooses a session's ID and Legion cannot
// tell it one. Measured on claude-agent-acp 0.120.1 with Claude Code 2.1.355 on 2026-12-27:
// session/new ignores _meta.claudeCode.options.sessionId and .reuseSessionId, and answers
// -32002 for .options.resume of an ID that has no transcript. The daemon needs its own ID,
// because it registers the pod's session with the broker under that ID before the agent has
// claimed its role (supervise/secrets.go, ensureRegistered).
//
// So the step makes the session with Claude Code itself, under the daemon's ID, and the shim then
// sends only session/resume. Three facts shape it, each measured the same day:
//
//   - A seed costs no model call. `claude -p --session-id <id> '/rename <title>'` wrote the
//     transcript and exited 0 with ANTHROPIC_BASE_URL pointing at a port nothing listens on.
//   - A second seed under an ID that already has a transcript is refused: "Session ID <id> is
//     already in use", exit 1. So an existing session is resumed, never seeded again.
//   - A transcript cut off while it was written is a dead end: the seed refuses it as already in
//     use, and the adapter answers -32002 to a session/resume of it. Removing it and seeding
//     again recovers, and the adapter then resumes it.
//
// The seed runs none of Legion's hooks. Claude Code runs SessionStart hooks during a /rename and
// no UserPromptSubmit hook (measured with a marker for each), and Legion's plugin registers
// Stop, StopFailure, PostToolUse, PostToolUseFailure and UserPromptSubmit and no SessionStart
// (packages/claude-envoy/src/legion-phase-hook.ts). The seed also passes no --plugin-dir and no
// --mcp-config, so no plugin and no MCP server of ours starts in it.
package claudeacp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Config is what Prepare needs.
type Config struct {
	// CLI is Claude Code itself, the same program the adapter is told to run.
	CLI string
	// ConfigDir is CLAUDE_CONFIG_DIR, where Claude Code keeps its transcripts.
	ConfigDir string
	// Cwd is the session's working directory, which decides where its transcript is kept.
	Cwd string
	// SessionID is the ID the daemon chose. The session carries it.
	SessionID string
	// Title names the session in Claude Code's own list, and is what the seed writes.
	Title string
	// Env is the environment the seed runs in, as os/exec takes it. Nil inherits this process's.
	Env []string
}

// Prepared is what the shim needs after the step.
type Prepared struct {
	// SessionID is the session to resume. It is Config.SessionID, always.
	SessionID string
	// Transcript is the file Claude Code keeps the session in.
	Transcript string
	// Seeded says whether this call made the session. False means it was already there.
	Seeded bool
	// Cleared says whether this call removed a transcript that neither the seed nor the adapter
	// could use, and made the session again.
	Cleared bool
}

// ErrNoSessionID refuses a call with no ID, because the whole step exists to carry the daemon's.
var ErrNoSessionID = errors.New("claudeacp: Prepare needs the session ID the daemon chose")

// Prepare makes sure Claude Code holds a session under cfg.SessionID that the adapter can resume,
// and returns what the shim needs. It starts no adapter and no agent of its own.
func Prepare(ctx context.Context, cfg Config) (*Prepared, error) {
	if cfg.SessionID == "" {
		return nil, ErrNoSessionID
	}
	if cfg.CLI == "" || cfg.ConfigDir == "" || cfg.Cwd == "" {
		return nil, fmt.Errorf("claudeacp: Prepare needs CLI, ConfigDir and Cwd, got %+v", cfg)
	}

	path := TranscriptPath(cfg.ConfigDir, cfg.Cwd, cfg.SessionID)
	prepared := &Prepared{SessionID: cfg.SessionID, Transcript: path}

	switch usable, err := transcriptUsable(path); {
	case err != nil:
		return nil, err
	case usable:
		return prepared, nil
	default:
		// Either there is nothing there, or what is there is no use to the seed or the adapter.
		if err := os.Remove(path); err == nil {
			prepared.Cleared = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("claudeacp: clearing the unusable transcript %s: %w", path, err)
		}
	}

	if err := seed(ctx, cfg); err != nil {
		return nil, err
	}
	switch usable, err := transcriptUsable(path); {
	case err != nil:
		return nil, err
	case !usable:
		return nil, fmt.Errorf("claudeacp: the seed of session %s left no transcript the adapter can resume at %s", cfg.SessionID, path)
	}
	prepared.Seeded = true
	return prepared, nil
}

// seed makes the session with Claude Code itself. The command reaches no model: /rename is
// Claude Code's own, and the seed passes no plugin directory and no MCP configuration.
func seed(ctx context.Context, cfg Config) error {
	title := cfg.Title
	if title == "" {
		title = cfg.SessionID
	}
	cmd := exec.CommandContext(ctx, cfg.CLI, "-p", "--session-id", cfg.SessionID, "/rename "+title)
	cmd.Dir = cfg.Cwd
	cmd.Env = cfg.Env
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("claudeacp: seeding session %s: %w: %s", cfg.SessionID, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// TranscriptPath is where Claude Code keeps a session of this working directory. It names the
// directory after the path, with every character that is not a letter, a digit or an underscore
// written as a hyphen: /work/acp-run.atsLFy becomes -work-acp-run-atsLFy (observed on Claude Code
// 2.1.355).
func TranscriptPath(configDir, cwd, sessionID string) string {
	return filepath.Join(configDir, "projects", projectDir(cwd), sessionID+".jsonl")
}

func projectDir(cwd string) string {
	var out strings.Builder
	out.Grow(len(cwd))
	for _, r := range cwd {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_':
			out.WriteRune(r)
		default:
			out.WriteByte('-')
		}
	}
	return out.String()
}

// transcriptUsable reports whether the file at path is a transcript the seed and the adapter can
// both use. A file that is not there is not usable, and neither is one whose last line was cut
// off: Claude Code refuses to seed over it and the adapter answers -32002 for it, so the only way
// on is to remove it.
func transcriptUsable(path string) (bool, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("claudeacp: reading the transcript %s: %w", path, err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), maxTranscriptLine)
	lines := 0
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if !json.Valid([]byte(line)) {
			return false, nil
		}
		lines++
	}
	if err := scanner.Err(); err != nil {
		// A line longer than the buffer is one this check cannot read, which is not the same as
		// a transcript that is cut off. Say so rather than clear a session that may be whole.
		return false, fmt.Errorf("claudeacp: reading the transcript %s: %w", path, err)
	}
	return lines > 0, nil
}

// maxTranscriptLine bounds one line of a transcript. Claude Code writes a whole tool result on
// one line, so this is larger than ACP's own limit.
const maxTranscriptLine = 64 << 20
