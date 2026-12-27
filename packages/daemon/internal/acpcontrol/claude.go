package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/claudeacp"
)

func init() { programs["claude-code"] = newClaude }

// claude is Claude Code under claude-agent-acp.
type claude struct{ cli, adapter string }

const claudeSession = "11111111-2222-4333-8444-555555555555"

func newClaude() (program, error) {
	p := claude{cli: os.Getenv("ACP_CONTROL_CLAUDE"), adapter: os.Getenv("ACP_CONTROL_CLAUDE_ADAPTER")}
	if p.cli == "" || p.adapter == "" {
		return nil, errors.New("ACP_CONTROL_CLAUDE names no Claude Code, or ACP_CONTROL_CLAUDE_ADAPTER no claude-agent-acp")
	}
	return p, nil
}

func (p claude) ready(ctx context.Context, home string, m model) (*exec.Cmd, error) {
	configDir, cwd := filepath.Join(home, "cfg"), filepath.Join(home, "work")
	for _, dir := range []string{configDir, cwd} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	settings := map[string]any{"model": m.name, "permissions": map[string]string{"defaultMode": "bypassPermissions"}}
	if m.key != "" {
		settings["apiKeyHelper"] = m.key
	}
	body, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(configDir, "settings.json"), body, 0o600); err != nil {
		return nil, err
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"), "LANG=C.UTF-8", "HOME=" + home, "TMPDIR=" + home, "CLAUDE_CONFIG_DIR=" + configDir,
		"ANTHROPIC_BASE_URL=" + m.url, "ANTHROPIC_MODEL=" + m.name, "ANTHROPIC_SMALL_FAST_MODEL=" + m.name,
		"ANTHROPIC_DEFAULT_HAIKU_MODEL=" + m.name, "ANTHROPIC_DEFAULT_SONNET_MODEL=" + m.name, "ANTHROPIC_DEFAULT_OPUS_MODEL=" + m.name,
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_EXECUTABLE=" + p.cli,
	}
	if m.key == "" {
		env = append(env, "ANTHROPIC_API_KEY=not-a-key")
	}
	if _, err := claudeacp.Prepare(ctx, claudeacp.Config{CLI: p.cli, ConfigDir: configDir, Cwd: cwd, SessionID: claudeSession, Title: "acp-control", Env: env}); err != nil {
		return nil, err
	}
	cmd := exec.Command("node", p.adapter)
	cmd.Dir, cmd.Env = cwd, env
	return cmd, nil
}

func (claude) open(ctx context.Context, c *acpclient.Conn, home string) (*acpclient.Session, error) {
	meta, err := claudeacp.LegionMeta().Meta()
	if err != nil {
		return nil, err
	}
	return c.Resume(ctx, claudeSession, acpclient.ReopenRequest{Cwd: filepath.Join(home, "work"), Meta: meta})
}

// compact is Claude Code's own command, which the adapter runs as a turn.
func (claude) compact(ctx context.Context, s *acpclient.Session) error {
	answer, err := s.Prompt(ctx, acp.PromptRequest{Prompt: blocks("/compact")})
	if err == nil && answer.StopReason != acp.StopReasonEndTurn {
		err = fmt.Errorf("it ended with %s", answer.StopReason)
	}
	return err
}

func (claude) failure(err error, heard []heard) int {
	status := 0
	for _, h := range heard {
		if h.kind == claudeacp.MethodRawSDKMessage {
			if s := claudeacp.RawStatus(h.params); s != 0 {
				status = s
			}
		}
	}
	if failure := claudeacp.TurnError(err, status); failure != nil {
		return failure.HTTPStatus
	}
	return 0
}

func (claude) background() string {
	return "Use the Bash tool with run_in_background set to true to run: sleep 5 && echo BGDONE. Do not wait for it and do not check on it. " +
		"Reply only STARTED. When you are told that it has finished, use the Bash tool, not in the background, to run exactly: sleep 20 && echo SLEPT. Then reply with its output."
}
