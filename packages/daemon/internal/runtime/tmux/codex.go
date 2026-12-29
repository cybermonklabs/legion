package tmux

import (
	"cmp"
	"fmt"
	"path/filepath"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

type codexLauncher struct {
	install                runtime.CodexInstall
	base, model, tokenFile string
}

func NewCodexLauncher(install runtime.CodexInstall, base, model, tokenFile string) Launcher {
	return codexLauncher{install: install, base: base, model: model, tokenFile: tokenFile}
}

func (codexLauncher) Marker() string { return " codex-bridge -- " }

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

func (l codexLauncher) Launch(spec runtime.SpawnSpec, host Host, promptFile string) (string, []string, error) {
	root, err := l.SessionsDir(spec, host, nil, "")
	if err != nil {
		return "", nil, err
	}
	home, err := runtime.CodexHome(root, spec)
	if err != nil {
		return "", nil, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	if err := host.Modes.MakeDirForPaneUser(filepath.Dir(root), host.Modes.SharedDir()); err != nil {
		return "", nil, fmt.Errorf("spawn %s: prepare the Codex launch homes: %w", spec.Claim, err)
	}
	model, err := runtime.ResolveCodexModel(l.base, cmp.Or(spec.Model, l.model))
	if err != nil {
		return "", nil, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	assignments := l.install.Environment(home, promptFile, spec)
	pairs := make([]string, 0, 2*len(assignments))
	for _, assignment := range assignments {
		pairs = append(pairs, "-e", assignment)
	}
	var writableRoots []string
	if !spec.Repository.IsZero() {
		located, err := workspace.Location(filepath.Dir(filepath.Dir(root)), spec.Repository, spec.Issue)
		if err != nil {
			return "", nil, err
		}
		writableRoots = []string{filepath.Join(located.Clone, ".git"), filepath.Join(located.Clone, ".jj")}
	}
	return shellprefix.Command(l.install.Argv(host.Legion, l.base, model, promptFile, l.tokenFile, writableRoots...)), pairs, nil
}
