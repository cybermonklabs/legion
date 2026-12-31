//go:build !linux

package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

var errRoleNamespacesNeedLinux = errors.New("launcher: a role's own namespaces need Linux")

func applyRoleNamespace(*syscall.SysProcAttr, bool) error { return errRoleNamespacesNeedLinux }

func roleNamespaceAttr(bool) (*syscall.SysProcAttr, error) { return nil, errRoleNamespacesNeedLinux }

func roleInit(context.Context, RoleInitConfig) error { return errRoleNamespacesNeedLinux }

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

func (m *manager) signalRoleTree(*child, syscall.Signal) error { return errRoleNamespacesNeedLinux }

func (m *manager) unstoppedRoleTree(*child) ([]int, error) { return nil, errRoleNamespacesNeedLinux }

var errAdoptionNeedsLinux = errors.New("ending every process of an agent needs Linux, where a process can adopt the orphans of what it starts")

func adoptOrphans() error { return errAdoptionNeedsLinux }

func (g *pidGuard) endBelow(func() error) error { return errAdoptionNeedsLinux }

func (g *pidGuard) signalBelow(syscall.Signal) error { return errAdoptionNeedsLinux }

func (g *pidGuard) unstoppedBelow() ([]int, error) { return nil, errAdoptionNeedsLinux }

func containDeletions(RoleCover, bool) error { return errRoleNamespacesNeedLinux }

func containEveryRoleCover(RoleCover, string, bool) error { return errRoleNamespacesNeedLinux }

func containWorkspaceRead(RoleCover, string, bool) (string, func(), error) {
	return "", nil, errRoleNamespacesNeedLinux
}

func mountEmptyReadOnlyDir(string) error { return errRoleNamespacesNeedLinux }

func nestedReadStarter(*exec.Cmd) (func(), error) { return nil, errRoleNamespacesNeedLinux }
