package tmux

import (
	"cmp"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type codexLauncher struct {
	install                                         runtime.CodexInstall
	base, model, tokenFile, adapter, skillInstaller string
}

// NewCodexLauncher is for panes whose launcher runs Codex, over ACP. adapter is the absolute path of codex-acp, which
// starts the Codex of install, and skillInstaller the absolute path of activate-role.
//
// The launcher gives Codex a home in the directory of the claim, so the skills that the installer links there are
// the role's own, and the conversation stays with the claim. XDG_STATE_HOME names that directory only to the
// launcher: Codex and what it starts keep the one of the pane. Codex reads the key of the model gateway from
// tokenFile.
func NewCodexLauncher(install runtime.CodexInstall, base, model, tokenFile, adapter, skillInstaller string) Launcher {
	return codexLauncher{install: install, base: base, model: model, tokenFile: tokenFile, adapter: adapter, skillInstaller: skillInstaller}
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

func (l codexLauncher) agentRun(spec runtime.SpawnSpec, host Host, run paneRun) (shimwire.LauncherStart, error) {
	root, prompt, err := run.onRealPaths(host.StateDir)
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	state, err := makeClaimDir(filepath.Join(agentStateRoot(root), string(spec.Claim)), "the directory of the agent's state", host.Modes)
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	model, err := runtime.ResolveCodexModel(l.base, cmp.Or(spec.Model, l.model))
	if err != nil {
		return shimwire.LauncherStart{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
	}
	return shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(spec.Generation, 10), Generation: spec.Generation, Claim: string(spec.Claim),
		TaskScope: spec.TaskScope,
		Env:       []string{"XDG_STATE_HOME=" + state, shimwire.ProcessKeyFileVariable + "=" + filepath.Join(state, processKeyFile)},
		Argv:      []string{"/bin/sh", "-c", paneStateHome(run.stateHome) + `exec "$@"`, "codex-acp", l.adapter},
		Agent: &shimwire.LauncherAgentOrder{
			Program: spec.AgentProgram, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(cmp.Or(spec.ServesAs, spec.Role)),
			Directory: run.workDir, Conversation: cmp.Or(spec.ResumeSession, spec.ResumeSessionID), Executable: l.install.Binary,
			Model: model.ID, Effort: model.Effort, ModelGateway: &shimwire.LauncherModelGateway{URL: l.base, TokenFile: l.tokenFile},
			RoleTextFile: prompt, SkillInstaller: l.skillInstaller, ProviderEnvDir: run.providerEnvDir, NewTries: launcherconn.AgentNewTries,
		},
	}, nil
}
