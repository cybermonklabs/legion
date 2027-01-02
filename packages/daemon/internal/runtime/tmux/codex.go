package tmux

import (
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type codexLauncher struct {
}

func NewCodexLauncher(install runtime.CodexInstall, base, model, tokenFile string) Launcher {
	return codexLauncher{}
}

func (codexLauncher) SessionsDir(spec runtime.SpawnSpec, host Host, _ map[string]string, _ string) (string, error) {
	return codexSessionsDir(host.StateDir, spec.Claim)
}

func codexSessionsDir(stateDir string, token claim.Token) (string, error) {
	state, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		return "", fmt.Errorf("locate the Codex state root: %w", err)
	}
	return filepath.Join(state, "codex", string(token)), nil
}
