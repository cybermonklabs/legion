//go:build !linux

package launcher

import (
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"syscall"
)

var errRoleNamespacesNeedLinux = errors.New("launcher: a role's own namespaces need Linux")

func applyRoleNamespace(*syscall.SysProcAttr, bool) error { return errRoleNamespacesNeedLinux }

func roleNamespaceAttr(bool) (*syscall.SysProcAttr, error) { return nil, errRoleNamespacesNeedLinux }

func roleInit(context.Context, RoleInitConfig) error { return errRoleNamespacesNeedLinux }

func rolePair() (*net.UnixConn, *os.File, error) { return nil, nil, errRoleNamespacesNeedLinux }

func (m *manager) runInHome(context.Context, roleCommand, *child) error {
	return errRoleNamespacesNeedLinux
}

// HomeCommand needs Linux.
func HomeCommand() error { return errRoleNamespacesNeedLinux }

func enterRoleUserNamespace(int) func(*syscall.SysProcAttr) { return func(*syscall.SysProcAttr) {} }

func waitForGroup(cmd *exec.Cmd) error {
	err := cmd.Wait()
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

func (g *pidGuard) endNamespace(*os.File) error { return errRoleNamespacesNeedLinux }

func (m *manager) endSpaces(...*roleSpace) error { return errRoleNamespacesNeedLinux }

func endUnheldRoleInit(int) error { return errRoleNamespacesNeedLinux }

var errAdoptionNeedsLinux = errors.New("--reap-orphans needs Linux, where a process can adopt the orphans of what it starts")

func adoptOrphans() error { return errAdoptionNeedsLinux }

func (g *pidGuard) endBelow(func() error) error { return errAdoptionNeedsLinux }

func containDeletions(RoleCover, bool) error { return errRoleNamespacesNeedLinux }

func containEveryRoleCover(RoleCover, string, bool) error { return errRoleNamespacesNeedLinux }

func containWorkspaceRead(RoleCover, string, bool) (string, func(), error) {
	return "", nil, errRoleNamespacesNeedLinux
}

func mountEmptyReadOnlyDir(string) error { return errRoleNamespacesNeedLinux }

func nestedReadStarter(*exec.Cmd) (func(), error) { return nil, errRoleNamespacesNeedLinux }

func (c Config) recordedHelper() string { return c.recordedHelperPath }

var errIsolationNeedsLinux = errors.New("a controller's own user namespace needs Linux")

func isolateControllerShim(*syscall.SysProcAttr, int, int) error { return errIsolationNeedsLinux }

func (m *manager) holdControllerIsolation(*child) error { return errIsolationNeedsLinux }

func endUnisolatedShim(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

func auxiliarySession(int) error { return nil }
