package tmux

import (
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// ClaudeLaunch names the programs of a Claude Code launch.
type ClaudeLaunch struct {
	Binary, PluginDir, Bun string
	Adapter                []string
	SkillInstaller         string
}

func NewClaudeLauncher(launch ClaudeLaunch) Launcher {
	return claudeLauncher{launch: launch}
}

type claudeLauncher struct{ launch ClaudeLaunch }

func ClaudeConfigDir(stateDir string, token claim.Token) string {
	return filepath.Join(ClaudeConfigRoot(stateDir), string(token))
}

func ClaudeConfigRoot(stateDir string) string { return filepath.Join(stateDir, "claude") }

func (claudeLauncher) SessionsDir(spec runtime.SpawnSpec, host Host, _ map[string]string, _ string) (string, error) {
	return filepath.Join(ClaudeConfigDir(host.StateDir, spec.Claim), "projects"), nil
}

func makeClaudeConfigDir(stateDir string, token claim.Token, modes paneuser.Modes) (string, error) {
	return makeClaimDir(ClaudeConfigDir(stateDir, token), "the Claude Code directory", modes)
}

func makeClaimDir(path, what string, modes paneuser.Modes) (string, error) {
	for _, dir := range []string{filepath.Dir(path), path} {
		if err := modes.MakeDirForPaneUser(dir, modes.SharedDir()); err != nil {
			return "", fmt.Errorf("%s: %w", what, err)
		}
	}
	return path, nil
}

func shareClaudeSessions(stateDir string, token claim.Token, modes paneuser.Modes) error {
	configDir, err := makeClaudeConfigDir(stateDir, token, modes)
	if err != nil {
		return err
	}
	return modes.ShareTheDaemonsTree(filepath.Join(configDir, "projects"))
}
