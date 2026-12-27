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
//   - A torn transcript is not the same as a useless one. A real conversation of 160,189 bytes
//     whose last record was cut mid-number still resumed; a seed cut from 2,960 bytes to 900 did
//     not, and the seed refused it as in use as well. The file alone does not say which, so
//     Prepare never removes one. Only Clear does, and only the adapter's own -32002 may call it.
//
// The seed starts none of Legion's plugin. Claude Code does run SessionStart hooks during a
// /rename, so this is not free: it holds because the seed passes no --plugin-dir and no plugin
// options, and Legion's hooks live in the plugin (packages/claude-envoy/hooks/hooks.json, which
// registers SessionStart, SubagentStart, UserPromptSubmit and Stop). Measured on 2026-12-27 with
// a plugin directory of that shape whose SessionStart hook writes a marker: the seed left no
// marker, and the control, the same program and the same command with --plugin-dir, left one. A
// hook a settings file configures would still run, so the settings file the seed reads must have
// none.
package claudeacp

import (
	"context"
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
	// Seeded says whether this call made the session. False means it was already there, and the
	// shim resumes it.
	Seeded bool
}

// ErrNoSessionID refuses a call with no ID, because the whole step exists to carry the daemon's.
var ErrNoSessionID = errors.New("claudeacp: Prepare needs the session ID the daemon chose")

// ErrSeedLostTheSession says that the seed ran and left no transcript to resume.
var ErrSeedLostTheSession = errors.New("claudeacp: the seed left no transcript")

// Prepare makes sure Claude Code holds a session under cfg.SessionID, and returns what the shim
// needs. It starts no adapter and no agent of its own, and it removes nothing.
func Prepare(ctx context.Context, cfg Config) (*Prepared, error) {
	if cfg.SessionID == "" {
		return nil, ErrNoSessionID
	}
	if cfg.CLI == "" || cfg.ConfigDir == "" || cfg.Cwd == "" {
		return nil, fmt.Errorf("claudeacp: Prepare needs CLI, ConfigDir and Cwd, got %+v", cfg)
	}

	path := TranscriptPath(cfg.ConfigDir, cfg.Cwd, cfg.SessionID)
	prepared := &Prepared{SessionID: cfg.SessionID, Transcript: path}

	switch there, err := transcriptThere(path); {
	case err != nil:
		return nil, err
	case there:
		return prepared, nil
	}

	if err := seed(ctx, cfg); err != nil {
		return nil, err
	}
	switch there, err := transcriptThere(path); {
	case err != nil:
		return nil, err
	case !there:
		return nil, fmt.Errorf("%w for session %s at %s", ErrSeedLostTheSession, cfg.SessionID, path)
	}
	prepared.Seeded = true
	return prepared, nil
}

// Clear removes the session's transcript, so that the next Prepare seeds it again. Only the
// adapter's own answer may call it: a session/resume that answered -32002 means the agent cannot
// open that transcript, and the seed refuses to write over it, so there is no way on without
// removing it. A transcript the adapter has not refused is a conversation, whatever shape its
// last record is in, and removing it loses that conversation.
func Clear(cfg Config) error {
	path := TranscriptPath(cfg.ConfigDir, cfg.Cwd, cfg.SessionID)
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("claudeacp: removing the transcript %s the adapter refused: %w", path, err)
	}
	return nil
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

// transcriptThere reports whether Claude Code holds a session at path. An empty file is not one:
// the seed itself writes records, and Claude Code refuses to seed over a file with bytes in it.
func transcriptThere(path string) (bool, error) {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("claudeacp: reading the transcript %s: %w", path, err)
	}
	return info.Size() > 0, nil
}
