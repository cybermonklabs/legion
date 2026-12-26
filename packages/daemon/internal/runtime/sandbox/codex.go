package sandbox

import (
	"cmp"
	"errors"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var codexInstall = runtime.CodexInstall{
	Binary: "/opt/legion/codex/bin/codex", Bun: "/usr/local/bin/bun", Plugin: "/opt/legion/codex-envoy",
	RoleEntry: "/opt/legion/claude-envoy/" + runtime.CodexRoleEntry,
}

type codexInputs struct {
	home, base, legion string
	model              runtime.CodexModel
	writableRoots      []string
}

func (l launch) runsCodex() bool { return runtime.Of(l.spec.Backend) == runtime.BackendCodex }

var errCodexVolume = errors.New("Codex requires a kept issue volume (a non-virtual microVM with runtime.kubernetes.sandbox.microvm.keep_volume: true)")

func (l launch) checkCodexVirtualVolume(existing *sandbox) error {
	if l.runsCodex() && l.virtual != nil && (existing == nil || !ownsKeptVolume(existing)) {
		return errCodexVolume
	}
	return nil
}

func (r *Runtime) codexInputs(l launch) (codexInputs, error) {
	if !keptVolume(l.kind, l.microVM, false) {
		return codexInputs{}, errCodexVolume
	}
	base := r.pod.Env[runtime.CodexURLVariable]
	model, err := runtime.ResolveCodexModel(base, cmp.Or(l.spec.Model, r.pod.Env[runtime.CodexModelVariable]))
	if err != nil {
		return codexInputs{}, err
	}
	root := filepath.Join(roleStateHome(l.slot()), "codex", string(l.spec.Claim))
	home, err := runtime.CodexHome(root, l.spec)
	if err != nil {
		return codexInputs{}, err
	}
	located, err := workspace.Location(TreeRoot, l.spec.Repository, l.spec.Issue)
	if err != nil {
		return codexInputs{}, err
	}
	writableRoots := []string{filepath.Join(located.Clone, ".git"), filepath.Join(located.Clone, ".jj"), filepath.Dir(located.Dir)}
	return codexInputs{home: home, base: base, model: model, legion: r.tools.Legion, writableRoots: writableRoots}, nil
}
