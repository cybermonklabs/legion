package launcher

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
)

// PackRefsSubcommand is `legion launcher`'s fourth hidden subcommand: the init of the namespaces
// the git lock sweep's pack runs git in (PackRefs), which the launcher runs itself, as it runs
// role-init, the trimmer's deleter and its workspace read.
const PackRefsSubcommand = "pack-refs"

// PackRefsSetupFailedExit is the status `legion launcher pack-refs` exits with for one thing alone:
// it failed before git started. It is role-init's status for the same failure, sysexits' EX_OSERR
// (RoleInitSetupFailedExit). The launcher reads it as a pack that did not start; any other end of
// the init that reports no wait status of git's is one whose git, if it had started, the kernel
// ended by SIGKILL with the namespace, or in a microVM pod the launcher's sweep of the init's user
// namespace did (packEnd).
const PackRefsSetupFailedExit = RoleInitSetupFailedExit

const packStatusFD = 3

// PackRefsConfig is `legion launcher pack-refs`'s resolved flags: the cover its namespace is built
// over, the volume's reviews directory covered beside it, the clone git runs in, the descriptor it
// reports git's wait status on, git's argv, the program and the arguments
// workspace.PackRefsCommand answers, and whether the pod runs in a GKE Sandbox microVM. Stdout and
// Stderr are the streams git writes to, the ones this process was given: the launcher's buffer of
// what the pack printed.
type PackRefsConfig struct {
	RoleCover
	ReviewsDir string    `json:"reviewsDir"`
	Clone      string    `json:"clone"`
	StatusFD   int       `json:"statusFd"`
	Argv       []string  `json:"argv"`
	Stdout     io.Writer `json:"-"`
	Stderr     io.Writer `json:"-"`
	MicroVM    bool      `json:"microVM"`
}

func (c PackRefsConfig) validate() error {
	if err := c.RoleCover.validate("pack-refs"); err != nil {
		return err
	}
	switch {
	case !filepath.IsAbs(c.ReviewsDir):
		return fmt.Errorf("pack-refs: the reviews directory %q is no absolute path", c.ReviewsDir)
	case !filepath.IsAbs(c.Clone):
		return fmt.Errorf("pack-refs: the clone %q is no absolute path", c.Clone)
	case c.StatusFD < packStatusFD:
		return fmt.Errorf("pack-refs: status descriptor %d is not one the launcher passes", c.StatusFD)
	case len(c.Argv) == 0:
		return errors.New("pack-refs: no git argv")
	}
	return nil
}

var packLaunch = func(cfg PackRefsConfig) (argv, env []string, err error) {
	self, err := os.Executable()
	if err != nil {
		return nil, nil, fmt.Errorf("find this binary: %w", err)
	}
	argv = append([]string{self, "launcher", PackRefsSubcommand}, cfg.flags()...)
	if cfg.MicroVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	argv = append(argv, "--reviews-dir", cfg.ReviewsDir, "--clone", cfg.Clone, "--status-fd", strconv.Itoa(cfg.StatusFD), "--")
	return append(argv, cfg.Argv...), nil, nil
}

// PackRefsArgv is the command line packLaunch runs one pack's init with for cfg, which the test of
// `legion launcher pack-refs` runs through that command (cmd/legion): a flag written here that the
// command does not register would end every pack with its usage, and no case of this package can
// see that, since a test binary is not `legion` and its cases re-enter their own helper instead.
func PackRefsArgv(cfg PackRefsConfig) ([]string, error) {
	argv, _, err := packLaunch(cfg)
	return argv, err
}

var packForwarded = []os.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGPIPE, syscall.SIGTERM}

// PackRefs is `legion launcher pack-refs`'s body: the init of the namespaces one pack runs git in.
// It refuses to run anywhere but where the launcher starts it (requireLaunched, told it runs in a
// microVM pod by cfg.MicroVM): the init of a PID namespace of its own, or in a microVM pod a
// process of the one-uid user namespace the launcher's clone makes. Run by hand, git would read
// the clone with nothing covered. It covers every directory some role's namespace covers through
// the containment the workspace read uses (containEveryRoleCover), stands in the clone, starts git
// as its child in a nested unprivileged user namespace (enterRoleUserNamespace) so git holds no
// capability over the covers, with the environment this process was started with, cfg's streams
// and no input, passes each signal of packForwarded it is sent on to git, and once git has ended
// reports git's own wait status on cfg's status descriptor.
//
// Every error it returns is a failure before git started, which the command exits
// PackRefsSetupFailedExit for. Once git has started it returns nil; a report it could not write it
// says on cfg.Stderr, and the launcher, reading none, takes git's end for a death by SIGKILL
// (packEnd).
func PackRefs(cfg PackRefsConfig) error {
	if err := cfg.validate(); err != nil {
		return err
	}
	if err := requireLaunched("pack-refs", cfg.MicroVM); err != nil {
		return err
	}
	caught := make(chan os.Signal, len(packForwarded))
	signal.Notify(caught, packForwarded...)
	defer signal.Stop(caught)
	syscall.CloseOnExec(cfg.StatusFD)
	if err := containEveryRoleCover(cfg.RoleCover, cfg.ReviewsDir, cfg.MicroVM); err != nil {
		return fmt.Errorf("pack-refs: %w", err)
	}
	if err := os.Chdir(cfg.Clone); err != nil {
		return fmt.Errorf("pack-refs: stand in the clone: %w", err)
	}
	git := exec.Command(cfg.Argv[0], cfg.Argv[1:]...)
	git.Stdout, git.Stderr = cfg.Stdout, cfg.Stderr
	git.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	enterRoleUserNamespace(0)(git.SysProcAttr)
	if err := git.Start(); err != nil {
		return fmt.Errorf("pack-refs: start %s: %w", cfg.Argv[0], err)
	}
	waited := make(chan struct{})
	go func() {
		_ = git.Wait()
		close(waited)
	}()
	for running := true; running; {
		select {
		case sig := <-caught:
			_ = git.Process.Signal(sig)
		case <-waited:
			running = false
		}
	}
	if git.ProcessState == nil {
		cfg.say("pack-refs: the wait for %s read no end of it, so none is reported", cfg.Argv[0])
		return nil
	}
	reportPackStatus(cfg, git.ProcessState)
	return nil
}

func reportPackStatus(cfg PackRefsConfig, state *os.ProcessState) {
	status, ok := state.Sys().(syscall.WaitStatus)
	if !ok {
		cfg.say("pack-refs: %s ended with no wait status to report (%T)", cfg.Argv[0], state.Sys())
		return
	}
	writeWaitStatus(cfg.StatusFD, "pack status", status, func(format string, args ...any) {
		cfg.say("pack-refs: "+format, args...)
	})
}

func writeWaitStatus(fd int, name string, status syscall.WaitStatus, logf func(format string, args ...any)) {
	file := os.NewFile(uintptr(fd), name)
	if file == nil {
		logf("no status pipe at descriptor %d", fd)
		return
	}
	if _, err := fmt.Fprintf(file, "%d", uint32(status)); err != nil {
		logf("report %s: %v", name, err)
	}
	_ = file.Close()
}

func (c PackRefsConfig) say(format string, args ...any) {
	if c.Stderr != nil {
		fmt.Fprintf(c.Stderr, format+"\n", args...)
	}
}
