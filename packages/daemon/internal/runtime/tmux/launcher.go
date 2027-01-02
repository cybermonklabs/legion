package tmux

import (
	"cmp"
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type Launcher interface {
	SessionsDir(spec runtime.SpawnSpec, host Host, env map[string]string, workDir string) (string, error)
	agentRun(spec runtime.SpawnSpec, host Host, run paneRun) (shimwire.LauncherStart, error)
}

type Host struct {
	StateDir string
	Modes    paneuser.Modes
}

// NewOmpLauncher is for panes whose launcher runs Oh My Pi, over ACP. file is the absolute path of the program that
// invocation starts, by which the launcher knows its process.
//
// Over ACP, Oh My Pi chooses the ID of a new conversation itself, so the daemon registers it at the secrets broker only
// once the agent names it (PrepareSessionAdoption). Where the daemon has no pane broker, the agent and its launcher
// present the token of dispatch_token_file. The order names no installer of skills: Legion's plugin gives a role its
// skills, and the directory that the installer would write is that of the person's own Oh My Pi, which all roles share.
// XDG_STATE_HOME names the directory of the launcher's own state only to the launcher: Oh My Pi and what it starts keep
// the one of the pane.
func NewOmpLauncher(prefix []string, invocation, file string) Launcher {
	return ompLauncher{prefix: prefix, invocation: invocation, file: file}
}

type ompLauncher struct {
	prefix           []string
	invocation, file string
}

func (ompLauncher) SessionsDir(_ runtime.SpawnSpec, _ Host, env map[string]string, workDir string) (string, error) {
	return ompdirs.SessionsDir(env, workDir)
}

func agentStateRoot(stateDir string) string { return filepath.Join(stateDir, "agents") }

func paneStateHome(stateHome string) string {
	if stateHome == "" {
		return "unset XDG_STATE_HOME; "
	}
	return "export XDG_STATE_HOME=" + shellprefix.Word(stateHome) + "; "
}

func (l ompLauncher) agentRun(spec runtime.SpawnSpec, host Host, run paneRun) (shimwire.LauncherStart, error) {
	root, prompt, err := run.onRealPaths(host.StateDir)
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	state, err := makeClaimDir(filepath.Join(agentStateRoot(root), string(spec.Claim)), "the directory of the agent's state", host.Modes)
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	conversation := spec.ResumeSession
	if spec.ResumeSessionFile != "" {
		if conversation = cmp.Or(spec.ResumeSessionID, sessionFileID(filepath.Base(spec.ResumeSessionFile))); conversation == "" {
			return shimwire.LauncherStart{}, fmt.Errorf("spawn %s: the session file %s names no conversation of Oh My Pi", spec.Claim, spec.ResumeSessionFile)
		}
	}
	command := paneStateHome(run.stateHome)
	environment := []string{"XDG_STATE_HOME=" + state, shimwire.ProcessKeyFileVariable + "=" + filepath.Join(state, processKeyFile),
		runtime.SessionExclusiveVariable + "=" + runtime.SessionExclusiveValue}
	if !run.sessionDatabase {
		environment = append(environment, ompsessions.StorageVariable+"="+ompsessions.FileStorage)
	}
	return shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(spec.Generation, 10), Generation: spec.Generation, Claim: string(spec.Claim),
		TaskScope: spec.TaskScope, Env: environment,
		Argv: []string{"/bin/sh", "-c", command + "exec " + omplaunch.WithPrefix(l.prefix, l.invocation) + ` "$@"`, "omp", "acp"},
		Agent: &shimwire.LauncherAgentOrder{
			Program: spec.AgentProgram, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(cmp.Or(spec.ServesAs, spec.Role)),
			Directory: run.workDir, Conversation: conversation, Executable: l.file, Model: spec.OhMyPiModel(),
			RoleTextFile: prompt, ProviderEnvDir: run.providerEnvDir, NewTries: launcherconn.AgentNewTries,
		},
	}, nil
}
