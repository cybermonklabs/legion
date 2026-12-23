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

const PackRefsSubcommand = "pack-refs"

const PackRefsSetupFailedExit = RoleInitSetupFailedExit

const packStatusFD = 3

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

type packLauncher func(cfg PackRefsConfig) (argv, env []string, err error)

// A test binary cannot run legion's subcommand, so tests supply a re-entrant helper instead.
func packLaunch(cfg PackRefsConfig) (argv, env []string, err error) {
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

func PackRefsArgv(cfg PackRefsConfig) ([]string, error) {
	argv, _, err := packLaunch(cfg)
	return argv, err
}

var packForwarded = []os.Signal{syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT, syscall.SIGPIPE, syscall.SIGTERM}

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
