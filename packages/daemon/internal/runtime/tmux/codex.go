package tmux

import (
	"cmp"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type codexLauncher struct {
	install                 runtime.CodexInstall
	base, model, tokenFile  string
	adapter, skillInstaller string
}

func NewCodexLauncher(install runtime.CodexInstall, base, model, tokenFile string) Launcher {
	return NewCodexAgentLauncher(install, base, model, tokenFile, "", "")
}

// NewCodexAgentLauncher is NewCodexLauncher for panes whose launcher also runs Codex itself, over ACP. adapter is the
// absolute path of codex-acp, which starts the Codex of install, and skillInstaller the absolute path of
// activate-role.
//
// The launcher gives Codex a home in the directory of the claim, so the skills that the installer links there are
// the role's own, and the conversation stays with the claim. XDG_STATE_HOME names that directory only to the
// launcher: Codex and what it starts keep the one of the pane. Codex reads the key of the model gateway from
// tokenFile. The pane keeps the registration at the secrets broker that follows its conversation, and its launcher
// presents the token of dispatch_token_file.
func NewCodexAgentLauncher(install runtime.CodexInstall, base, model, tokenFile, adapter, skillInstaller string) Launcher {
	return codexLauncher{install: install, base: base, model: model, tokenFile: tokenFile, adapter: adapter, skillInstaller: skillInstaller}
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

func (l codexLauncher) agentRun(spec runtime.SpawnSpec, host Host, run paneRun) (shimwire.LauncherStart, error) {
	if l.adapter == "" {
		return shimwire.LauncherStart{}, fmt.Errorf("spawn %s: the daemon resolved no codex-acp, which the launcher of a pane runs Codex with", spec.Claim)
	}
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
