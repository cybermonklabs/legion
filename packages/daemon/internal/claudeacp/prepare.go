// Package claudeacp is what the worker's shim needs to run Claude Code under the Agent Client
// Protocol: the step before the adapter starts, and what the adapter's messages mean. The shim
// speaks ACP through packages/envoy/acpclient, which knows no agent program; this package holds
// what is Claude Code's alone.
//
// The step before the start exists because claude-agent-acp chooses a session's ID and takes none
// from the client: session/new ignores _meta.claudeCode.options.sessionId and .reuseSessionId, and
// answers -32002 for .options.resume of an ID with no transcript. The daemon needs its own ID,
// because it registers the pod's session with the broker under that ID before the agent has
// claimed its role (supervise/secrets.go, ensureRegistered). So the step makes the session with
// Claude Code itself, under the daemon's ID, and the shim sends only session/resume.
//
// What shapes it, measured on claude-agent-acp 0.120.1 with Claude Code 2.1.355 on 2026-12-27:
//
//   - `claude -p --session-id <id> '/rename <title>'` writes the transcript and calls no model: it
//     exited 0 with ANTHROPIC_BASE_URL at a port nothing listens on.
//   - A second seed under an ID that has a transcript is refused as already in use. So a session
//     that is there is resumed, never seeded again.
//   - A torn transcript can still be a conversation. One of 160,189 bytes whose last record was cut
//     resumed; a seed cut from 2,960 bytes to 900 did not. So Prepare changes no file that is there.
//   - Claude Code runs SessionStart hooks during a /rename. Legion's are in its plugin
//     (packages/claude-envoy/hooks/hooks.json), and the seed passes no --plugin-dir, so none run: a
//     probe plugin's SessionStart hook left its marker with --plugin-dir and none without. A hook in
//     the settings file would run.
package claudeacp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Config is what Prepare needs.
type Config struct {
	// CLI is Claude Code itself, the same program the adapter is told to run.
	CLI string
	// ConfigDir is CLAUDE_CONFIG_DIR, where Claude Code keeps its transcripts. Env must set the
	// same one.
	ConfigDir string
	// Cwd is the session's working directory.
	Cwd string
	// SessionID is the ID the daemon chose. The session carries it.
	SessionID string
	// Title names the session in Claude Code's own list. Empty uses the ID.
	Title string
	// Env is the environment the seed runs in, as os/exec takes it. Nil inherits this process's.
	Env []string
}

// Prepared is what the shim needs after the step.
type Prepared struct {
	// SessionID is the session to resume: Config.SessionID, always.
	SessionID string
	// Transcript is the file Claude Code keeps the session in.
	Transcript string
	// Seeded says whether this call made the session. False means it was already there.
	Seeded bool
}

var (
	// ErrNoSessionID refuses a call with no ID, because the step exists to carry the daemon's.
	ErrNoSessionID = errors.New("claudeacp: Prepare needs the session ID the daemon chose")
	// ErrSeedLostTheSession says that the seed ran and left no transcript to resume.
	ErrSeedLostTheSession = errors.New("claudeacp: the seed left no transcript")
	// ErrHoldsConversation answers SetAsideSeed where the transcript has a reply of the model.
	ErrHoldsConversation = errors.New("claudeacp: the transcript holds a conversation")
)

// Prepare makes sure Claude Code holds a session under cfg.SessionID. It starts no adapter, and it
// changes no transcript that is there.
func Prepare(ctx context.Context, cfg Config) (*Prepared, error) {
	if cfg.SessionID == "" {
		return nil, ErrNoSessionID
	}
	if cfg.CLI == "" || cfg.ConfigDir == "" || cfg.Cwd == "" {
		return nil, errors.New("claudeacp: Prepare needs CLI, ConfigDir and Cwd")
	}

	path, err := findTranscript(cfg.ConfigDir, cfg.SessionID)
	if err != nil {
		return nil, err
	}
	if path != "" {
		return &Prepared{SessionID: cfg.SessionID, Transcript: path}, nil
	}
	if err := seed(ctx, cfg); err != nil {
		return nil, err
	}
	path, err = findTranscript(cfg.ConfigDir, cfg.SessionID)
	if err != nil {
		return nil, err
	}
	if path == "" {
		return nil, fmt.Errorf("%w for session %s in %s", ErrSeedLostTheSession, cfg.SessionID, cfg.ConfigDir)
	}
	return &Prepared{SessionID: cfg.SessionID, Transcript: path, Seeded: true}, nil
}

// assistantRecord matches a reply of the model in a transcript, also in one that is torn.
var assistantRecord = regexp.MustCompile(`"type"\s*:\s*"assistant"`)

// SetAsideSeed moves a transcript that the adapter refused to resume out of Claude Code's way, so
// that the next Prepare can seed the session again. It is for a seed that was cut off while it was
// written, which neither the adapter nor a new seed takes.
//
// The adapter's -32002 is not proof of that by itself: it answers the same where claude ended
// before it was ready ("Query closed before response received", src/v1/acp-agent.ts), such as for
// a bad setting. So a transcript with a reply of the model is a conversation, and SetAsideSeed
// answers ErrHoldsConversation and leaves it. It deletes nothing: the file stays beside, as
// <id>.jsonl.refused.
func SetAsideSeed(configDir, sessionID string) error {
	path, err := findTranscript(configDir, sessionID)
	if err != nil || path == "" {
		return err
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("claudeacp: reading the transcript the adapter refused: %w", err)
	}
	if assistantRecord.Match(body) {
		return fmt.Errorf("%w: %s", ErrHoldsConversation, path)
	}
	if err := os.Rename(path, path+".refused"); err != nil {
		return fmt.Errorf("claudeacp: setting the refused seed aside: %w", err)
	}
	return nil
}

// seed makes the session with Claude Code itself.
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

// findTranscript is the session's transcript, and empty where there is none or it has no bytes. It
// looks in every project directory, as the launcher's transcript keeper does, because the name of
// a project directory is Claude Code's own encoding of the working directory.
func findTranscript(configDir, sessionID string) (string, error) {
	projects := filepath.Join(configDir, "projects")
	entries, err := os.ReadDir(projects)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("claudeacp: looking for session %s: %w", sessionID, err)
	}
	for _, entry := range entries {
		path := filepath.Join(projects, entry.Name(), sessionID+".jsonl")
		info, err := os.Stat(path)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue
		case err != nil:
			return "", fmt.Errorf("claudeacp: looking for session %s: %w", sessionID, err)
		case info.Mode().IsRegular() && info.Size() > 0:
			return path, nil
		}
	}
	return "", nil
}
