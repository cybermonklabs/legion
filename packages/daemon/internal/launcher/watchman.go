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

// The pod's watchman: jj's file monitor for the issue's workspace. A jj command first snapshots the
// working copy, and with no monitor that snapshot reads the metadata of every file of the tree: on
// an issue volume, tens of seconds for a tree of a few hundred thousand files, on every command.
// With watchman (fsmonitor.backend, which workspace-init sets in the clone's jj configuration) jj
// asks watchman which files changed since the clock its last snapshot kept, and reads only those.
//
// The launcher runs one watchman for the pod's life, since a role's generation runs as the init of
// its own PID namespace and a server one role started would die with that generation. The launcher
// starts it at once, before any role starts and beside the role starts, which never wait for it:
// watchman's first crawl of the tree takes as long as one walk of it. Only once the crawl has ended
// does the init make the socket every generation is told (WatchmanSockVariable, publishWatchman):
// a role's jj that comes earlier finds no server there and walks the tree at once, as it does with
// no watchman, rather than waiting on the crawl and then walking the tree anyway, since its tree
// state holds no clock of this watchman yet. The init then makes one snapshot through watchman
// (primeWatchman), so the working copy's tree state holds watchman's clock before a role's jj needs
// it; without that, the first jj command through a new watchman walks the whole tree once, since a
// clock of no watchman or of an earlier one reads as a fresh instance. Either way a role's jj starts
// no watchman of its own.
//
// watchman runs anything a client of its socket asks it to: a trigger is a command watchman runs as
// itself whenever a file it names changes, and every role reaches the socket. So it runs where a
// role could run that command itself, never as the launcher: in the user, mount, PID and IPC
// namespaces of `legion launcher watchman` (Watchman), or in a microVM pod its user, mount and IPC
// namespaces, covered through the one function the launcher's workspace read and the init of the
// git lock sweep's pack use (containEveryRoleCover, by way of containWorkspaceRead), and in the
// role's own unprivileged user namespace nested in it (enterRoleUserNamespace), where those covers
// are locked. Every directory a role's namespace covers — the roles directory, with every role's
// launcher token, among them — is an empty filesystem there.
//
// The socket every role is told, watchman's listener, its statefile and its log are in
// WatchmanDir, which the worker image makes, owned by the runtime user, and which no role's
// namespace covers: every role connects to the socket at the same path. The roles of an issue are
// no boundary against each other (each writes the clone and its configuration), so the directory
// is not one either.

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

// The names in WatchmanDir, and the pidfile's in the init's home (watchmanPaths). watchman listens
// on its listener, and the socket every generation is told is a symbolic link to it that the init
// makes once watchman's crawl has ended (Watchman). Its statefile, which it never writes
// (--no-save-state) but must name in a directory the runtime user can write (the image's default
// is not one), and its log, which every role can read: watchman writes its start, its crawl and
// its end there as well as its errors.
const (
	watchmanSocketName   = "sock"
	watchmanListenerName = "listener"
	watchmanStateName    = "state"
	watchmanPidName      = "pid"
	watchmanLogName      = "log"
)

// watchmanSocket is the socket every generation is told for the watchman whose directory is dir.
func watchmanSocket(dir string) string { return filepath.Join(dir, watchmanSocketName) }

// watchmanPaths are the flags that name every path watchman would otherwise make under its
// default state directory, which the image's runtime user cannot write: sock, the socket it serves
// or reaches, the statefile and the log in the watchman directory dir, and the pidfile in private,
// the init's own home. In a gVisor pod the pidfile holds watchman's pid in the init's own PID
// namespace, which in the container names another process (a thread of the launcher, say), so it
// is kept where no role would read it. watchman's own client computes the same three even when it
// starts no server, and fails where it cannot make the default directory, so it is given them too.
func watchmanPaths(dir, private, sock string) []string {
	return []string{
		"--unix-listener-path=" + sock,
		"--statefile=" + filepath.Join(dir, watchmanStateName),
		"--pidfile=" + filepath.Join(private, watchmanPidName),
		"--logfile=" + filepath.Join(dir, watchmanLogName),
	}
}

// watchmanConfig is watchman's global configuration (WATCHMAN_CONFIG_FILE), which the init writes in
// its own home, which goes with the init and which only watchman and the commands it runs reach. It
// adds jj's .jj to the version-control directories watchman ignores, and watchman puts the cookie
// files of its syncs in the first of those that the watched directory holds: an issue workspace's
// .git is a file, not a directory, so without this the
// cookies would go at the workspace's root, where a jj that walks the tree while a sync runs (a
// snapshot made without watchman) would take one for a new file of the working copy.
const watchmanConfig = `{"ignore_vcs": [".git", ".svn", ".hg", ".jj"]}` + "\n"

// watchmanConfigName is the configuration's name in the init's home.
const watchmanConfigName = "watchman.json"

// The bounds of the init's steps. The socket comes within a second of watchman's start. A crawl of
// the 455,000 files of the largest tree measured took 40 s under gVisor at 3 vCPUs, and the first
// snapshot through watchman, which reads every file's metadata once, about as long; the bounds leave
// room for a node many times slower. Before the socket is made nothing waits on these steps; during
// the first snapshot a role's jj waits on the working copy's lock, as it would on any snapshot.
const (
	watchmanSocketWait   = 30 * time.Second
	watchmanCommandBound = 2 * time.Minute
	watchmanCrawlBound   = 30 * time.Minute
	watchmanPrimeBound   = 30 * time.Minute
)

// watchmanRestartDelay is how long the launcher waits before it starts a watchman that ended again,
// doubled at each end that follows a run shorter than watchmanSteadyRun, up to watchmanRestartMax:
// a watchman the kernel's out-of-memory killer ended, that a client of its socket shut down, or that
// this sandbox cannot run, is not started again and again, each start crawling the whole tree. A
// test shortens the delay.
var watchmanRestartDelay = 30 * time.Second

const (
	watchmanRestartMax = 15 * time.Minute
	watchmanSteadyRun  = 15 * time.Minute
)

// watchmanForwarded are the signals the init handles and passes on to watchman: the stop's SIGTERM,
// and the others the Go runtime would end the init on, whose end would end watchman by SIGKILL.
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

// say writes one line of the init's own on Stdout. A config with no Stdout says nothing.
func (c WatchmanConfig) say(format string, args ...any) {
	if c.Stdout != nil {
		fmt.Fprintf(c.Stdout, format+"\n", args...)
	}
}

// watchmanLaunch is the command line and the extra environment that run the init of the pod's
// watchman: this binary's own hidden subcommand, with the cover on the command line from the one
// table role-init's, the deleter's, the workspace read's and the pack's are written from
// (RoleCover.flags), MicroVMFlag where cfg.MicroVM says the pod runs in a GKE Sandbox microVM, then
// the workspace and the state directory. A test replaces it with its re-entrant helper, since a test
// binary is not `legion`.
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

// watchmanEnv is what a generation of this launcher is told about the pod's watchman: where this
// launcher serves one (sock, which serveWatchman answers), WatchmanSockVariable is its socket, over
// whatever value the container or the start command carried, whether or not watchman answers there
// yet, since a jj that finds no server at the socket walks the tree as it does without watchman;
// where it serves none, the variable is taken out, so no generation is pointed at a watchman nothing
// in its pod runs. The socket's path is this launcher's alone, as the test database's DSN is
// (testPGEnv): the daemon sends none.
func watchmanEnv(env []string, sock string) []string {
	if sock == "" {
		return shimwire.WithoutEnv(env, WatchmanSockVariable)
	}
	return mergeEnv(env, []string{WatchmanSockVariable + "=" + sock})
}

// serveWatchman runs the pod's watchman for the issue's workspace until ctx ends, starting it again
// after each end (watchmanRestartDelay), and answers its socket, which every generation is told
// (watchmanEnv), and a channel closed once its loop has returned, so Run can wait for it. It serves
// none, says why in one line and answers no socket and a closed channel where the launcher is not
// its container's first process (containerInit: only PID 1 holds the pod's life), where its working
// directory, the issue's workspace in a pod (Config.Workspace in a test), is a virtual-mode pod's
// workspace under virtualRoot (inVirtualRoot), whose working copy runs no file monitor and whose
// tree a crawl would walk through vwsd's mount, a fallback's link to its checkout included, where
// that directory is no workspace of the layout provisioning lays out (the controller's pod), where
// the image has no watchman, or where it has no directory for watchman's socket
// (Config.WatchmanDir in a test, WatchmanDir otherwise). A start that fails is a line too, and is
// tried again, as an end is: no role waits on watchman, and a pod whose watchman never serves runs
// its roles' jj as before it had one.
func serveWatchman(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) (string, <-chan struct{}) {
	done := make(chan struct{})
	off := func(format string, args ...any) (string, <-chan struct{}) {
		log.linef("launcher: watchman: off reason="+format, args...)
		close(done)
		return "", done
	}
	if cfg.Actor {
		return off("watchman not yet available in actor mode")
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
	// Read here, in the caller's own goroutine, and not in the loop's: a package variable a test
	// replaces, which a goroutine still reading it after the test restored it would race.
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

// runWatchman runs one init of the pod's watchman (Watchman) to its end, the launcher's own child
// started through guard as a server (pidGuard.startServer), so PID 1's reaper leaves its exit to
// this wait and the memory guard spares the init and the children it starts itself, watchman
// among them, but not the command a client's trigger has watchman start. It runs in the
// namespaces a role's generation gets (roleNamespaceAttr) and a process group of its own, which
// ctx's end stops: SIGTERM to the group, which the init passes on to watchman, then SIGKILL after
// procgroup.StopGrace. The init's lines, and what watchman prints before it turns its output to
// its log file, reach the launcher's log behind `launcher: `. In a gVisor pod the init's end ends
// every process of its PID namespace, watchman and what it started among them. A microVM pod's
// init has no PID namespace of its own, so the launcher holds its user namespace from the start,
// as it holds a microVM role-init's, and once the init has ended kills every process left in that
// namespace or one nested under it (sweepUserNamespace). It answers how the init ended, in words
// for the launcher's line.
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
	// Handled before the namespace is set up, so a stop that comes meanwhile is held here and passed
	// on to watchman as soon as it has started: main's own handler would take a SIGTERM or a SIGINT
	// and pass it to nothing, and this process would start watchman for a launcher that is stopping.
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
	// A signal ends watchman with its listener left behind, and a listener left there would read as
	// this watchman's to the wait for it (awaitSocket), whose client would then find nothing
	// listening; the socket every generation is told is this init's to make once watchman's crawl
	// has ended, and one an earlier init left (a SIGKILL, before its own removal) would lead a
	// role's jj to this watchman before its crawl, the wait the socket's late making exists to spare.
	for _, name := range []string{watchmanSocketName, watchmanListenerName} {
		if err := os.Remove(filepath.Join(cfg.StateDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("watchman: remove the %s an earlier watchman left: %w", name, err)
		}
	}
	// watchman's own environment, and its client's: the home the read's jj gets (launcherReadEnv),
	// the configuration above, and that home as its temporary directory, since the container's /tmp
	// is an empty filesystem here that only this namespace's root may write.
	env := append(launcherReadEnv(home), "WATCHMAN_CONFIG_FILE="+config, "TMPDIR="+home)
	server := exec.Command(program, append([]string{"--foreground", "--no-save-state"}, watchmanPaths(cfg.StateDir, home, listener)...)...)
	server.Env = env
	server.Stdout, server.Stderr = cfg.Stderr, cfg.Stderr
	// A process group of watchman's own, so the stop the launcher sends to this init's group reaches
	// watchman once, as this process passes it on, and not a second time beside it.
	server.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	enterRoleUserNamespace(0)(server.SysProcAttr)
	if err := server.Start(); err != nil {
		return fmt.Errorf("watchman: start %s: %w", program, err)
	}
	ended := make(chan struct{})
	go func() {
		// Its error is watchman's end, which the line below names from ProcessState.
		_ = server.Wait()
		close(ended)
	}()
	// ctx ends with a stop alone: a snapshot through watchman that runs when watchman ends needs
	// nothing more of it and finishes (within watchmanPrimeBound), rather than being killed with a
	// lock of the shared clone in hand.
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
			// watchman can be gone and not yet waited for, which the signal answers and nothing reads.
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
	// The socket goes with watchman, so a role's jj finds no server until the next one is ready.
	if err := os.Remove(watchmanSocket(cfg.StateDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
		cfg.say("watchman: the socket every role is told was not removed (%s)", errLine(err))
	}
	// A snapshot that runs on after watchman's end still stops with a stop of the container.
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

// publishWatchman makes the socket every generation is told, in the watchman directory dir, a
// symbolic link to watchman's listener there, by a rename over the name, so a client sees either
// no socket or the whole link.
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

// primeWatchman readies the workspace for every role's jj once watchman has started: it waits for
// watchman's listener (until watchman ends, ended), has watchman watch the workspace
// (`watch-project`, which in this release returns once watchman's first crawl of the tree has
// ended), waits for that crawl to end in any case (a query, which watchman answers only then), and
// sends on crawled, on which the init makes the socket every role is told. It then makes one
// snapshot of the working copy through watchman, so its tree state holds this watchman's clock:
// a role's jj that comes meanwhile waits on the working copy's lock and then reads that clock, and
// one that took the lock first walks the tree once, as it would with no watchman. Each step says
// how long it took. Each command it runs starts in the role's own unprivileged user namespace
// (nestedReadStarter), with env, the init's own environment, and with home, the init's own, for
// the client's pidfile; the snapshot runs after the workspace guards (guardRead), with no
// configuration but the setting that turns watchman on and the read's own (launcherReadConfig): no
// configuration a role wrote reaches it, as none reaches the launcher's read. ctx ends only with a
// stop of the container, and a step it ends says so. It answers whether watchman should keep
// running: false where it could not watch the workspace or wait for its crawl.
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
	// jj moves its clock forward only after a snapshot that leaves no file of the working copy
	// untracked (one over snapshot.max-new-file-size, say): until then it keeps the clock it had,
	// and a clock of an earlier watchman makes every jj command walk the whole tree.
	if !keptWatchmanClock(cfg.Workspace, clock.Clock) {
		cfg.say("watchman: the first snapshot through watchman took %s and kept no clock of this watchman, as jj does while a file of the working copy stays untracked; jj in the workspace walks the whole tree until a snapshot leaves none", took)
		return true
	}
	cfg.say("watchman: the first snapshot through watchman took %s; jj in the workspace now reads only what watchman says changed", took)
	return true
}

// keptWatchmanClock is whether the tree state of the working copy of the jj workspace ws holds a
// clock of the watchman whose current clock is current: one with the same start time, pid and
// root number, whatever its tick.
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

// watchmanClockForm is the form of a watchman clock: c:<start time>:<pid>:<root number>:<tick>.
var watchmanClockForm = regexp.MustCompile(`c:[0-9]+:[0-9]+:[0-9]+:[0-9]+`)

// watchmanReply is what every answer of watchman's client has: the error it names, if any. An
// answer with more embeds it.
type watchmanReply struct {
	Error string `json:"error"`
}

// failed is the error the answer names, nil for none. Its receiver is a pointer so that only a
// pointer, which json.Unmarshal needs, is an answer watchmanAnswer takes.
func (r *watchmanReply) failed() error {
	if r.Error == "" {
		return nil
	}
	return errors.New(r.Error)
}

// watchmanAnswer decodes out, one JSON answer of watchman's client, into answer, and answers the
// error the answer names, if any.
func watchmanAnswer(out string, answer interface{ failed() error }) error {
	if err := json.Unmarshal([]byte(out), answer); err != nil {
		return fmt.Errorf("watchman's answer cannot be read (%v): %s", err, out)
	}
	return answer.failed()
}

// awaitSocket waits until sock is a socket, reading it every 50 ms, for up to bound, until ctx ends
// (a stop), or until watchman has ended (ended), which no socket follows.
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

// errLine is err's text as one line of the launcher's log: its lines, each trimmed and the empty
// ones dropped, joined with "; " (workspace.OutputLines).
func errLine(err error) string {
	return strings.Join(workspace.OutputLines(err.Error()), "; ")
}
