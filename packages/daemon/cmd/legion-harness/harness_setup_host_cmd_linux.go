package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hosttrust"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolusers"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/cli"
)

func init() {
	registerHarnessCommand(newHarnessSetupHostCommand)
}

func newHarnessSetupHostCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "setup-host",
		Short: "as root, set this machine up to run the harness as its own service, with each session's tools run as the session's owner",
		Args:  cli.NoArguments,
	}
	var flags setupHostFlags
	cmd.Flags().StringArrayVar(&flags.allow, "allow", nil, "USER=EMAIL: a Unix user whose sessions' tools may run as that user, and the person whose authority that user's connections carry; repeat, or separate with commas")
	cmd.Flags().StringArrayVar(&flags.credentials, "credential", nil, "NAME=FILE: copy a file the service reads into "+hostConfigDir+"/NAME; the original stays where it is")
	cmd.Flags().StringArrayVar(&flags.replace, "replace", nil, "overwrite this --credential when "+hostConfigDir+" already holds a different one")
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		if err := runSetupHost(ctx, flags, stdout); err != nil {
			fmt.Fprintf(stderr, "legion-harness setup-host: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runSetupHost(ctx context.Context, flags setupHostFlags, stdout io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this executable: %w", err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return fmt.Errorf("resolve this executable: %w", err)
	}
	release := filepath.Dir(exe)
	s := &hostSetup{
		root: "/", sys: osHost{}, out: stdout, exe: exe,
		helper: hostBinary{source: filepath.Join(release, "legion-toolwrap"), path: toolwrap.HostHelperPath(), caps: helperCapabilities},
		reaper: hostBinary{source: filepath.Join(release, "legion-toolreap"), path: toolwrap.HostReaperPath()},
	}
	return s.run(ctx, flags)
}

// osHost is the machine itself. Each program it runs is checked first as the service checks its
// own executables: owned by root, with no directory on its path that anyone else may write.
type osHost struct{}

func (osHost) Euid() int { return os.Geteuid() }

func (osHost) Account(ctx context.Context, name string) (toolusers.User, bool, error) {
	return toolusers.LookupAccount(ctx, name)
}

func (osHost) AddServiceUser(ctx context.Context, name, home string) error {
	_, err := runTrusted(ctx, "/usr/sbin/useradd", "--system", "--user-group", "--home-dir", home, "--no-create-home", "--shell", "/usr/sbin/nologin", name)
	return err
}

func (osHost) Owner(path string) (uint32, uint32, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return 0, 0, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("%s has no owner", path)
	}
	return stat.Uid, stat.Gid, nil
}

func (osHost) Chown(path string, uid, gid uint32) error { return os.Lchown(path, int(uid), int(gid)) }

func (osHost) TrustedExecutable(path string) error { return hosttrust.CheckPath(path, 0) }

// Capabilities reads a file's capabilities in the form setcap takes, "" for none.
func (osHost) Capabilities(path string) (string, error) {
	out, err := runTrusted(context.Background(), "/usr/sbin/getcap", path)
	if err != nil {
		return "", err
	}
	text := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(out), path))
	text = strings.TrimSpace(strings.TrimPrefix(text, "="))
	return strings.Replace(text, "+ep", "=ep", 1), nil
}

func (osHost) SetCapabilities(path, caps string) error {
	args := []string{caps, path}
	if caps == "" {
		args = []string{"-r", path}
	}
	_, err := runTrusted(context.Background(), "/usr/sbin/setcap", args...)
	return err
}

func (osHost) LoadToolUsers(ctx context.Context, path string, executorUID uint32) (map[string]toolusers.User, error) {
	return toolusers.Load(ctx, path, executorUID)
}

func (osHost) Systemctl(ctx context.Context, args ...string) error {
	_, err := runTrusted(ctx, "/usr/bin/systemctl", args...)
	return err
}

func runTrusted(ctx context.Context, path string, args ...string) (string, error) {
	if err := hosttrust.CheckPath(path, 0); err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/sbin:/usr/bin:/sbin:/bin"}
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return string(out), fmt.Errorf("%s %s: %w: %s", path, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	if err != nil {
		return string(out), fmt.Errorf("%s: %w", path, err)
	}
	return string(out), nil
}
