package launcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// WatchmanSubcommand is `legion launcher`'s fifth hidden subcommand: the init of the namespaces the
// pod's watchman runs in (Watchman), which the launcher runs itself, as it runs role-init, the
// trimmer's deleter, its workspace read and its pack's init.
const WatchmanSubcommand = "watchman"

// WatchmanSetupFailedExit is the status `legion launcher watchman` exits with for a failure before
// watchman started: role-init's status for the same failure (RoleInitSetupFailedExit).
const WatchmanSetupFailedExit = RoleInitSetupFailedExit

// WatchmanDir is the directory of the pod's watchman under FixedRoot, the worker image's: the
// socket every generation is told (watchmanSocket), watchman's listener, its statefile and its log.
// WatchmanSockVariable is the variable that names the socket to every generation and to watchman's
// own client, which jj's is.
const (
	WatchmanDir          = FixedRoot + "/watchman"
	WatchmanSockVariable = "WATCHMAN_SOCK"
)

const (
	watchmanSocketName   = "sock"
	watchmanListenerName = "listener"
	watchmanStateName    = "state"
	watchmanPidName      = "pid"
	watchmanLogName      = "log"
)

func watchmanSocket(dir string) string { return filepath.Join(dir, watchmanSocketName) }

func watchmanPaths(dir, private, sock string) []string {
	return []string{
		"--unix-listener-path=" + sock,
		"--statefile=" + filepath.Join(dir, watchmanStateName),
		"--pidfile=" + filepath.Join(private, watchmanPidName),
		"--logfile=" + filepath.Join(dir, watchmanLogName),
	}
}

const watchmanConfig = `{"ignore_vcs": [".git", ".svn", ".hg", ".jj"]}` + "\n"

const watchmanConfigName = "watchman.json"

const (
	watchmanSocketWait   = 30 * time.Second
	watchmanCommandBound = 2 * time.Minute
	watchmanCrawlBound   = 30 * time.Minute
	watchmanPrimeBound   = 30 * time.Minute
)

var watchmanRestartDelay = 30 * time.Second

const (
	watchmanRestartMax = 15 * time.Minute
	watchmanSteadyRun  = 15 * time.Minute
)

var watchmanForwarded = []os.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGTERM}

// WatchmanConfig is `legion launcher watchman`'s resolved flags: the cover its namespace is built
// over, whether the pod runs in a GKE Sandbox microVM, the issue's workspace watchman watches and
// the directory of the socket every role is told and of watchman's listener, statefile and log.
// Stdout and Stderr are where the init writes its own lines and watchman its output, the ones this
// process was given: the launcher's log.
type WatchmanConfig struct {
	RoleCover
	MicroVM   bool      `json:"microVM"`
	Workspace string    `json:"workspace"`
	StateDir  string    `json:"stateDir"`
	Stdout    io.Writer `json:"-"`
	Stderr    io.Writer `json:"-"`
}

func (c WatchmanConfig) validate() error {
	if err := c.RoleCover.validate("watchman"); err != nil {
		return err
	}
	switch {
	case !filepath.IsAbs(c.Workspace):
		return fmt.Errorf("watchman: the workspace %q is no absolute path", c.Workspace)
	case !filepath.IsAbs(c.StateDir):
		return fmt.Errorf("watchman: the state directory %q is no absolute path", c.StateDir)
	}
	return nil
}

func (c WatchmanConfig) say(format string, args ...any) {
	if c.Stdout != nil {
		fmt.Fprintf(c.Stdout, format+"\n", args...)
	}
}

var watchmanLaunch = func(cfg WatchmanConfig) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", WatchmanSubcommand}, cfg.flags()...)
	if cfg.MicroVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	return append(argv, "--workspace", cfg.Workspace, "--state-dir", cfg.StateDir), nil, nil
}

// WatchmanArgv is the command line watchmanLaunch runs the init with for cfg, which the test of
// `legion launcher watchman` runs through that command (cmd/legion): a flag written here that the
// command does not register would end every start with its usage.
func WatchmanArgv(cfg WatchmanConfig) ([]string, error) {
	argv, _, err := watchmanLaunch(cfg)
	return argv, err
}

func watchmanEnv(env []string, sock string) []string {
	if sock == "" {
		return shimwire.WithoutEnv(env, WatchmanSockVariable)
	}
	return mergeEnv(env, []string{WatchmanSockVariable + "=" + sock})
}

func serveWatchman(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) (string, <-chan struct{}) {
	done := make(chan struct{})
	off := func(format string, args ...any) (string, <-chan struct{}) {
		log.linef("launcher: watchman: off reason="+format, args...)
		close(done)
		return "", done
	}
	if !containerInit() {
		return off("the launcher is pid %d, not the container's first process, so it does not hold the pod's life", os.Getpid())
	}
	dir := cfg.Workspace
	if dir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return off("the launcher cannot read its working directory (%q)", err.Error())
		}
		dir = wd
	}
	if _, virtual := inVirtualRoot(dir); virtual {
		return off("the workspace %q is a virtual workspace, whose working copy runs no file monitor", dir)
	}
	if _, err := workspace.WorkspaceOf(dir); err != nil {
		return off("the working directory %q is no issue workspace (%q)", dir, err.Error())
	}
	if _, err := exec.LookPath("watchman"); err != nil {
		return off("the image has no watchman (%q)", err.Error())
	}
	stateDir := cfg.WatchmanDir
	if stateDir == "" {
		stateDir = WatchmanDir
	}
	if info, err := os.Stat(stateDir); err != nil {
		return off("the image has no directory %s for watchman's socket (%q)", stateDir, err.Error())
	} else if !info.IsDir() {
		return off("the image's %s for watchman's socket is no directory", stateDir)
	}
	delay, launch := watchmanRestartDelay, watchmanLaunch
	run := WatchmanConfig{RoleCover: cfg.cover(), MicroVM: cfg.MicroVM, Workspace: dir, StateDir: stateDir}
	go func() {
		defer close(done)
		wait := delay
		for {
			began := time.Now()
			ended := runWatchman(ctx, launch, run, log, guard)
			if ctx.Err() != nil {
				return
			}
			ran := time.Since(began)
			if ran >= watchmanSteadyRun {
				wait = delay
			}
			log.linef("launcher: watchman: %s after %s; it starts again in %s", ended, ran.Round(time.Second), wait)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(2*wait, watchmanRestartMax)
		}
	}()
	return watchmanSocket(stateDir), done
}

func runWatchman(ctx context.Context, launch func(WatchmanConfig) ([]string, []string, error), run WatchmanConfig, log *roleLog, guard *pidGuard) string {
	argv, extra, err := launch(run)
	if err != nil {
		return fmt.Sprintf("did not start (%q)", err.Error())
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = mergeEnv(os.Environ(), extra)
	_, output := log.writers("launcher")
	cmd.Stdout, cmd.Stderr = output, output
	procgroup.Configure(cmd)
	if err := applyRoleNamespace(cmd.SysProcAttr, run.MicroVM); err != nil {
		return fmt.Sprintf("did not start (%q)", err.Error())
	}
	if _, err := guard.startServer(cmd); err != nil {
		return fmt.Sprintf("did not start (%q)", err.Error())
	}
	var user *os.File
	if run.MicroVM {
		if user, err = holdRoleNamespace(cmd.Process.Pid); err != nil {
			refusal := fmt.Sprintf("was ended at its start, since the launcher could not hold its init's user namespace, which it ends watchman's processes by (%q)", err.Error())
			if ended := endUnheldRoleInit(cmd.Process.Pid); ended != nil {
				refusal += fmt.Sprintf("; the end of the init and what it started failed (%q)", ended.Error())
			}
			_ = cmd.Wait()
			guard.done(cmd.Process.Pid)
			flushRoleOutput([]io.Writer{output})
			return refusal
		}
		defer func() { _ = user.Close() }()
	}
	waited := cmd.Wait()
	guard.done(cmd.Process.Pid)
	flushRoleOutput([]io.Writer{output})
	ended := "its init ended"
	if cmd.ProcessState != nil {
		ended += " (" + cmd.ProcessState.String() + ")"
	} else if waited != nil {
		ended += fmt.Sprintf(" (%q)", waited.Error())
	}
	if user != nil {
		if err := sweepUserNamespace(user); err != nil {
			ended += fmt.Sprintf(", and left processes the launcher could not end (%q)", err.Error())
		}
	}
	return ended
}

// Watchman is `legion launcher watchman`'s body: the init of the namespaces the pod's watchman runs
// in. It refuses to run anywhere but where the launcher starts it (requireLaunched, told it runs in
// a microVM pod by cfg.MicroVM): run by hand, watchman would run with nothing covered. It covers
// every directory some role's namespace covers and gives itself a home on an empty filesystem of its
// own (containWorkspaceRead), writes watchman's configuration there (watchmanConfig), removes what
// an earlier watchman left in cfg.StateDir, and starts watchman as its child, in the foreground,
// listening on its listener, in the role's own unprivileged user namespace nested in this one
// (enterRoleUserNamespace) and a process group of its own, saving no state between starts, so no
// trigger a client registered outlives the watchman it was registered with. It then prepares the
// workspace (primeWatchman) while it passes each signal of watchmanForwarded on to watchman, makes
// the socket every generation is told once watchman's crawl has ended (publishWatchman), removes it
// once watchman has ended, and returns, saying how. A watch or a crawl that fails stops watchman,
// and the socket is never made, so a role's jj finds no server and walks the tree, as with no
// watchman; a first snapshot that fails leaves it running, and a role's first jj makes that
// snapshot.
//
// Every error it returns is a failure before watchman started, which the command exits
// WatchmanSetupFailedExit for. Once watchman has started it returns nil.
func Watchman(cfg WatchmanConfig) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	if err := requireLaunched("watchman", cfg.MicroVM); err != nil {
		return err
	}
	caught := make(chan os.Signal, len(watchmanForwarded))
	signal.Notify(caught, watchmanForwarded...)
	defer signal.Stop(caught)
	program, err := exec.LookPath("watchman")
	if err != nil {
		return fmt.Errorf("watchman: no watchman on PATH (%s)", os.Getenv("PATH"))
	}
	jj, err := exec.LookPath("jj")
	if err != nil {
		return fmt.Errorf("watchman: no jj on PATH (%s) to make the first snapshot with", os.Getenv("PATH"))
	}
	home, release, err := containWorkspaceRead(cfg.RoleCover, cfg.Workspace, cfg.MicroVM)
	if err != nil {
		return fmt.Errorf("watchman: %w", err)
	}
	defer release()
	config := filepath.Join(home, watchmanConfigName)
	if err := os.WriteFile(config, []byte(watchmanConfig), 0o644); err != nil {
		return fmt.Errorf("watchman: write watchman's configuration: %w", err)
	}
	if err := os.WriteFile(filepath.Join(home, readUserConfig), nil, 0o600); err != nil {
		return fmt.Errorf("watchman: write the first snapshot's empty jj configuration: %w", err)
	}
	listener := filepath.Join(cfg.StateDir, watchmanListenerName)
	for _, name := range []string{watchmanSocketName, watchmanListenerName} {
		if err := os.Remove(filepath.Join(cfg.StateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("watchman: remove the %s an earlier watchman left: %w", name, err)
		}
	}
	env := append(launcherReadEnv(home), "WATCHMAN_CONFIG_FILE="+config, "TMPDIR="+home)
	server := exec.Command(program, append([]string{"--foreground", "--no-save-state"}, watchmanPaths(cfg.StateDir, home, listener)...)...)
	server.Env = env
	server.Stdout, server.Stderr = cfg.Stderr, cfg.Stderr
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	enterRoleUserNamespace(0)(server.SysProcAttr)
	if err := server.Start(); err != nil {
		return fmt.Errorf("watchman: start %s: %w", program, err)
	}
	ended := make(chan struct{})
	go func() {
		_ = server.Wait()
		close(ended)
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	primed := make(chan bool, 1)
	crawled := make(chan struct{}, 1)
	go func() { primed <- primeWatchman(ctx, ended, crawled, cfg, program, jj, listener, home, env) }()
	stopping := false
	for running := true; running; {
		select {
		case sig := <-caught:
			stopping = true
			cancel()
			_ = server.Process.Signal(sig)
		case <-crawled:
			crawled = nil
			if stopping {
				break
			}
			if err := publishWatchman(cfg.StateDir); err != nil {
				cfg.say("watchman: the socket every role is told was not made (%s); watchman stops, and jj in the workspace walks the whole tree, as it does with no watchman", errLine(err))
				_ = server.Process.Signal(syscall.SIGTERM)
				break
			}
			cfg.say("watchman: serving at %s", watchmanSocket(cfg.StateDir))
		case keep := <-primed:
			primed = nil
			if !keep {
				_ = server.Process.Signal(syscall.SIGTERM)
			}
		case <-ended:
			running = false
		}
	}
	if err := os.Remove(watchmanSocket(cfg.StateDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		cfg.say("watchman: the socket every role is told was not removed (%s)", errLine(err))
	}
	for primed != nil {
		select {
		case <-primed:
			primed = nil
		case <-caught:
			cancel()
		}
	}
	cfg.say("watchman: watchman ended (%s)", server.ProcessState)
	return nil
}

func publishWatchman(dir string) error {
	next := watchmanSocket(dir) + ".next"
	if err := os.Remove(next); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Symlink(watchmanListenerName, next); err != nil {
		return err
	}
	return os.Rename(next, watchmanSocket(dir))
}

func primeWatchman(ctx context.Context, ended <-chan struct{}, crawled chan<- struct{}, cfg WatchmanConfig, program, jj, sock, home string, env []string) bool {
	failed := func(step string, err error) bool {
		if ctx.Err() != nil {
			cfg.say("watchman: %s stopped with the container", step)
			return false
		}
		cfg.say("watchman: %s failed (%s); watchman stops, and jj in the workspace walks the whole tree, as it does with no watchman", step, errLine(err))
		return false
	}
	if err := awaitSocket(ctx, ended, sock, watchmanSocketWait); err != nil {
		return failed("the wait for its socket", err)
	}
	client := func(bound time.Duration, stdin []byte, args ...string) (string, error) {
		bounded, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		argv := append(append([]string{program, "--no-spawn", "--no-pretty"}, watchmanPaths(cfg.StateDir, home, sock)...), args...)
		return workspace.RunCommand(bounded, nestedReadStarter, bound, time.Now(), env, "/", stdin, argv)
	}
	began := time.Now()
	out, err := client(watchmanCrawlBound, nil, "watch-project", cfg.Workspace)
	var watched struct {
		watchmanReply
		Watch        string `json:"watch"`
		RelativePath string `json:"relative_path"`
	}
	if err == nil {
		err = watchmanAnswer(out, &watched)
	}
	if err == nil && watched.Watch == "" {
		err = fmt.Errorf("watchman named no watched directory: %s", out)
	}
	if err != nil {
		return failed("the watch of "+cfg.Workspace, err)
	}
	cfg.say("watchman: watching %s; watch-project, which waits for watchman's first crawl, took %s", cfg.Workspace, time.Since(began).Round(time.Millisecond))
	began = time.Now()
	options := map[string]any{
		"expression": []string{"false"}, "fields": []string{"name"}, "empty_on_fresh_instance": true,
		"sync_timeout": watchmanCrawlBound.Milliseconds(),
	}
	if watched.RelativePath != "" {
		options["relative_root"] = watched.RelativePath
	}
	query, err := json.Marshal([]any{"query", watched.Watch, options})
	if err != nil {
		return failed("the crawl of "+cfg.Workspace, err)
	}
	out, err = client(watchmanCrawlBound, query, "-j")
	var answered watchmanReply
	if err == nil {
		err = watchmanAnswer(out, &answered)
	}
	if err != nil {
		return failed("the crawl of "+cfg.Workspace, err)
	}
	cfg.say("watchman: the crawl of %s has ended; the wait for it after watch-project took %s", cfg.Workspace, time.Since(began).Round(time.Millisecond))
	crawled <- struct{}{}
	began = time.Now()
	if err := guardRead(cfg.Workspace); err != nil {
		cfg.say("watchman: no first snapshot through watchman (%s); a role's first jj command walks the whole tree once", errLine(err))
		return true
	}
	bounded, cancel := context.WithTimeout(ctx, watchmanPrimeBound)
	defer cancel()
	snapshot := append(append([]string{jj, `--config=fsmonitor.backend="watchman"`}, launcherReadConfig...),
		"log", "--no-graph", "--color=never", "-r", "@", "-T", "commit_id")
	if _, err := workspace.RunCommand(bounded, nestedReadStarter, watchmanPrimeBound, began, append(env, WatchmanSockVariable+"="+sock), cfg.Workspace, nil, snapshot); err != nil {
		if ctx.Err() != nil {
			cfg.say("watchman: the first snapshot through watchman stopped with the container")
			return true
		}
		cfg.say("watchman: the first snapshot through watchman failed (%s); a role's first jj command walks the whole tree once", errLine(err))
		return true
	}
	took := time.Since(began).Round(time.Millisecond)
	out, err = client(watchmanCommandBound, nil, "clock", watched.Watch)
	var clock struct {
		watchmanReply
		Clock string `json:"clock"`
	}
	if err == nil {
		err = watchmanAnswer(out, &clock)
	}
	if err != nil {
		if ctx.Err() != nil {
			cfg.say("watchman: the first snapshot through watchman took %s; the read of watchman's clock stopped with the container", took)
			return true
		}
		cfg.say("watchman: the first snapshot through watchman took %s; watchman's clock could not be read (%s), so whether jj kept it is not known", took, errLine(err))
		return true
	}
	if !keptWatchmanClock(cfg.Workspace, clock.Clock) {
		cfg.say("watchman: the first snapshot through watchman took %s and kept no clock of this watchman, as jj does while a file of the working copy stays untracked; jj in the workspace walks the whole tree until a snapshot leaves none", took)
		return true
	}
	cfg.say("watchman: the first snapshot through watchman took %s; jj in the workspace now reads only what watchman says changed", took)
	return true
}

func keptWatchmanClock(ws, current string) bool {
	end := strings.LastIndexByte(current, ':')
	if !watchmanClockForm.MatchString(current) || end < 0 {
		return false
	}
	state, err := os.ReadFile(filepath.Join(ws, ".jj", "working_copy", "tree_state"))
	if err != nil {
		return false
	}
	instance := current[:end+1]
	for _, kept := range watchmanClockForm.FindAll(state, -1) {
		if strings.HasPrefix(string(kept), instance) {
			return true
		}
	}
	return false
}

var watchmanClockForm = regexp.MustCompile(`c:[0-9]+:[0-9]+:[0-9]+:[0-9]+`)

type watchmanReply struct {
	Error string `json:"error"`
}

func (r *watchmanReply) failed() error {
	if r.Error == "" {
		return nil
	}
	return errors.New(r.Error)
}

func watchmanAnswer(out string, answer interface{ failed() error }) error {
	if err := json.Unmarshal([]byte(out), answer); err != nil {
		return fmt.Errorf("watchman's answer cannot be read (%v): %s", err, out)
	}
	return answer.failed()
}

func awaitSocket(ctx context.Context, ended <-chan struct{}, sock string, bound time.Duration) error {
	deadline := time.Now().Add(bound)
	for {
		if info, err := os.Lstat(sock); err == nil && info.Mode()&os.ModeSocket != 0 {
			return nil
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("no socket at %s within %s", sock, bound)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ended:
			return fmt.Errorf("watchman ended before its socket was at %s", sock)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func errLine(err error) string {
	return strings.Join(workspace.OutputLines(err.Error()), "; ")
}
