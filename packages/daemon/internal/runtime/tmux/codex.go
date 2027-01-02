package tmux

import (
	"cmp"
	"fmt"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type codexLauncher struct {
	install                runtime.CodexInstall
	base, model, tokenFile string
}

func NewCodexLauncher(install runtime.CodexInstall, base, model, tokenFile string) Launcher {
	return codexLauncher{install: install, base: base, model: model, tokenFile: tokenFile}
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
