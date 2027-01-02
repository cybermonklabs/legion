package tmux

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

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
	Launch(spec runtime.SpawnSpec, host Host, promptFile string) (inner string, pairs []string, err error)
	Marker() string
	SessionsDir(spec runtime.SpawnSpec, host Host, env map[string]string, workDir string) (string, error)
}

type Host struct {
	StateDir, Legion string
	Modes            paneuser.Modes
	Session          string
}

func NewOmpLauncher(prefix []string, invocation string) Launcher {
	return NewOmpAgentLauncher(prefix, invocation, "", "")
}

// NewOmpAgentLauncher is NewOmpLauncher for panes whose launcher also runs Oh My Pi itself, over ACP. file is the
// absolute path of the program that invocation starts, by which that launcher knows its process.
//
// Over ACP, Oh My Pi chooses the ID of a new conversation itself, so the daemon registers it at the secrets broker only
// once the agent names it (PrepareSessionAdoption). Where the daemon has no pane broker, the agent and its launcher
// present the token of dispatch_token_file.
// skillInstaller is the absolute path of activate-role. The launcher has it link the skills of the role into the
// directory of the claim, because all roles share the directory of the person's own Oh My Pi. XDG_STATE_HOME names
// the directory of the launcher's own state only to the launcher: Oh My Pi and what it starts keep the one of the
// pane.
func NewOmpAgentLauncher(prefix []string, invocation, file, skillInstaller string) Launcher {
	return ompLauncher{prefix: prefix, invocation: invocation, file: file, skillInstaller: skillInstaller}
}

type ompLauncher struct {
	prefix                           []string
	invocation, file, skillInstaller string
}

func (l ompLauncher) Launch(spec runtime.SpawnSpec, host Host, promptFile string) (string, []string, error) {
	var pairs []string
	if spec.ResumeSessionFile != "" {
		pairs = []string{"-e", runtime.SessionExclusiveVariable + "=" + runtime.SessionExclusiveValue}
	}
	return innerCommand(l.prefix, l.invocation, spec, host.Session, promptFile), pairs, nil
}

func (ompLauncher) Marker() string { return "omp" }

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
			RoleTextFile: prompt, SkillInstaller: l.skillInstaller, ProviderEnvDir: run.providerEnvDir, NewTries: launcherconn.AgentNewTries,
			CutTurn: spec.CutTurn,
		},
	}, nil
}

func agentMarkers(launchers map[runtime.Backend]Launcher) (markers []string, agents string) {
	var names []string
	for backend, launcher := range launchers {
		markers = append(markers, launcher.Marker())
		names = append(names, runtime.Backends[backend].Name)
	}
	slices.Sort(markers)
	slices.Sort(names)
	return slices.Compact(markers), strings.Join(names, " or ")
}
