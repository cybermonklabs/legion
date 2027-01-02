package tmux

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
)

const (
	launcherRecordsDir = "launchers"
	launcherStartBound = 2 * time.Minute
)

func launcherTokenFlag(path string) string { return " --token-file " + shellprefix.Word(path) + " " }

// launcherShellCommand is the command of a pane whose process is a launcher: it starts the agent
// program when the daemon orders it, and ends everything below it with the pane. It runs in the
// workspace of the agent, by which VerifyTaskWorktree knows the pane.
func launcherShellCommand(c shimCommand, loc runtime.Locator, role claim.Role, stopGrace time.Duration) string {
	return "cd " + shellprefix.Word(c.workspace) + " && " + paneExec(c) + " pane-host launcher --connect " + shellprefix.Word(c.streamAddress) + launcherTokenFlag(c.bootTokenFile) +
		"--role " + shellprefix.Word(string(role)) + " --sandbox " + shellprefix.Word(c.socket) +
		" --pod-uid " + shellprefix.Word(loc.LauncherID()) + " --" + shimwire.ReapOrphansFlag + " --stop-grace " + stopGrace.String()
}

const processKeyFile = "legion-process-key.pem"

type agentRunner interface {
	agentRun(spec runtime.SpawnSpec, host Host, run paneRun) (shimwire.LauncherStart, error)
}

type paneRun struct {
	promptFile, workDir, providerEnvDir, stateHome string
	sessionDatabase                                bool
}

func (r paneRun) onRealPaths(stateDir string) (root, prompt string, err error) {
	if root, err = filepath.EvalSymlinks(stateDir); err != nil {
		return "", "", fmt.Errorf("locate the state of the agent: %w", err)
	}
	if prompt, err = filepath.Rel(stateDir, r.promptFile); err != nil {
		return "", "", fmt.Errorf("locate the text of the role: %w", err)
	}
	return root, filepath.Join(root, prompt), nil
}

func (l claudeLauncher) agentRun(spec runtime.SpawnSpec, host Host, run paneRun) (shimwire.LauncherStart, error) {
	root, prompt, err := run.onRealPaths(host.StateDir)
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	// The worker shim uses the same directory, so a role goes on with its conversation in either of them.
	configDir, err := makeClaudeConfigDir(root, spec.Claim, host.Modes)
	if err != nil {
		return shimwire.LauncherStart{}, err
	}
	conversation := spec.ResumeSession
	if spec.ResumeSessionFile != "" {
		if conversation, err = claudelaunch.ResumeSession(ClaudeConfigDir(host.StateDir, spec.Claim), spec.ResumeSessionFile); err != nil {
			return shimwire.LauncherStart{}, fmt.Errorf("spawn %s: %w", spec.Claim, err)
		}
	}
	order := &shimwire.LauncherAgentOrder{
		Program: spec.AgentProgram, Issue: spec.Issue, Role: string(spec.Role), RoleType: string(cmp.Or(spec.ServesAs, spec.Role)),
		Directory: run.workDir, Conversation: conversation, Executable: l.launch.Binary, Model: spec.Model,
		RoleTextFile: prompt, PluginDirs: []string{l.launch.PluginDir}, SkillInstaller: l.launch.SkillInstaller,
		ProviderEnvDir: run.providerEnvDir, NewTries: launcherconn.AgentNewTries, CutTurn: spec.CutTurn,
	}
	servers := claudelaunch.MCPServers(l.launch.Bun, l.launch.PluginDir, configDir)
	for _, name := range slices.Sorted(maps.Keys(servers)) {
		order.ToolServers = append(order.ToolServers, shimwire.LauncherToolServer{
			Name: name, Command: servers[name].Command, Args: servers[name].Args, Env: servers[name].Env,
		})
	}
	return shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(spec.Generation, 10), Generation: spec.Generation, Claim: string(spec.Claim),
		TaskScope: spec.TaskScope, Argv: l.launch.Adapter,
		Env: append(claudelaunch.Environment(configDir), "XDG_STATE_HOME="+configDir,
			shimwire.ProcessKeyFileVariable+"="+filepath.Join(configDir, processKeyFile)), Agent: order,
	}, nil
}

// startInPane orders the agent of an opened pane, once the pane's launcher has connected.
func (r *Runtime) startInPane(ctx context.Context, loc runtime.Locator, order paneOrder) error {
	ctx, cancel := context.WithTimeout(ctx, launcherStartBound)
	defer cancel()
	session, err := r.awaitLauncher(ctx, loc)
	if err != nil {
		return fmt.Errorf("the launcher of pane %s did not connect: %w", loc.Tmux.Pane, err)
	}
	command, err := order.command(session.EnvoyProgram, session.EnvoyCommand)
	if err != nil {
		return err
	}
	if err := r.paneLaunchers.CheckAgentRun(loc.Claim, session, command); err != nil {
		return err
	}
	return r.paneLaunchers.Start(ctx, loc.Claim, session, command)
}

// recordLauncher keeps on the disk which process is the launcher of the claim's run, before that gets its
// first order. The launcher can outlive its pane, and a start that fails gives the daemon no locator. The
// records stand beside the secret files, because the boot deletes those of a claim that has no locator.
func (r *Runtime) recordLauncher(loc runtime.Locator) error {
	raw, err := json.Marshal(loc)
	if err != nil {
		return err
	}
	path, own := r.launcherRecord(loc.Claim), paneuser.Modes{}
	if err := own.MakeDir(filepath.Dir(path), own.Dir()); err != nil {
		return err
	}
	return own.WriteFile(path, own.File(), string(raw))
}

func (r *Runtime) launcherRecord(token claim.Token) string {
	return filepath.Join(r.stateDir, launcherRecordsDir, string(token)+".json")
}

// recordedLauncher is the claim's launcher that was recorded last, if that process still runs.
func (r *Runtime) recordedLauncher(token claim.Token) (loc runtime.Locator, runs bool, err error) {
	raw, err := os.ReadFile(r.launcherRecord(token))
	if errors.Is(err, fs.ErrNotExist) {
		return runtime.Locator{}, false, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &loc)
	}
	if err != nil {
		return runtime.Locator{}, false, fmt.Errorf("read the recorded launcher of %s: %w", token, err)
	}
	_, inc, err := r.paneOf(loc)
	if err != nil {
		return runtime.Locator{}, false, err
	}
	ticks, alive, err := r.startTicks(inc.pid)
	return loc, alive && ticks == inc.ticks, err
}

func (r *Runtime) awaitLauncher(ctx context.Context, loc runtime.Locator) (*launcherconn.Session, error) {
	for {
		turn, cancel := context.WithTimeout(ctx, time.Second)
		session, err := r.paneLaunchers.Await(turn, loc.Claim, loc.LauncherID())
		cancel()
		if err == nil || ctx.Err() != nil {
			return session, err
		}
		obs, probeErr := r.Probe(ctx, loc)
		if probeErr == nil && obs.Kind != runtime.Alive && obs.Kind != runtime.Uncertain {
			return nil, errors.New(obs.Detail)
		}
	}
}

// LauncherResolver admits the launcher of a pane by the boot token of its run, which resolve reads
// as it does for a worker shim.
func (r *Runtime) LauncherResolver(resolve stream.HelloResolver) stream.LauncherResolver {
	return func(hello shimwire.LauncherHello) (stream.LauncherHandler, shimwire.LauncherHelloAck, string) {
		token, generation, stale, known, err := resolve(hello.Token)
		own := runtime.Locator{Claim: token, Tmux: &runtime.TmuxLocator{Generation: generation}}
		switch {
		case err != nil:
			r.log.Warn("tmux runtime: could not resolve the boot token of a launcher; it dials again", "error", err)
			return nil, shimwire.LauncherHelloAck{}, "launcher token could not be read"
		case !known:
			return nil, shimwire.LauncherHelloAck{}, "unknown launcher token"
		case stale || hello.PodUID != own.LauncherID():
			return nil, shimwire.LauncherHelloAck{}, "launcher of another run"
		}
		issue, _ := token.Issue()
		return r.paneLaunchers.Accept(token, issue, time.Time{}, hello), shimwire.LauncherHelloAck{AgentRuns: true}, ""
	}
}

// agentEnded says whether the launcher of a pane tells that its agent has ended, and keeps that the
// program did not know the conversation of the run.
func (r *Runtime) agentEnded(loc runtime.Locator) bool {
	state, connected := r.paneLaunchers.State(loc.Claim, loc.LauncherID())
	if !connected || state.Child != nil || state.LastExit == nil || state.LastExit.Generation != loc.Tmux.Generation {
		return false
	}
	if state.LastExit.Code == shimwire.LauncherExitConversationUnknown {
		r.trackedMu.Lock()
		r.conversationUnknown[loc.LauncherID()] = true
		r.trackedMu.Unlock()
	}
	return true
}

func (r *Runtime) knewNoConversation(loc runtime.Locator) bool {
	r.trackedMu.Lock()
	defer r.trackedMu.Unlock()
	return r.conversationUnknown[loc.LauncherID()]
}

// stopLauncherPane closes a pane. Its launcher gets the hangup and ends all that runs below it before
// it ends itself, so the end of its process is the proof that no work of the agent is left. A pane that
// is not the launcher's any more is left alone: the launcher had its hangup when it lost the pane.
func (r *Runtime) stopLauncherPane(ctx context.Context, loc runtime.Locator, pane string, inc incarnation, v verdict) error {
	if v.verified() {
		if err := r.killPane(ctx, loc, pane); err != nil {
			return err
		}
	}
	v, err := r.awaitNotRunning(ctx, pane, inc, r.stopGrace)
	switch {
	case err != nil:
		return fmt.Errorf("stop %s: %w", loc.Claim, err)
	case v.verified() || v.reason == reasonListingFailed:
		return fmt.Errorf("stop %s: its launcher still runs: %s", loc.Claim, describeVerdict(pane, inc, v))
	}
	r.untrack(loc)
	return nil
}
