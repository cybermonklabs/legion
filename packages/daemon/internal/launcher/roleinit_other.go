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

func sweepUserNamespace(*os.File) error { return errRoleNamespacesNeedLinux }

func endUnheldRoleInit(int) error { return errRoleNamespacesNeedLinux }

func containDeletions(RoleCover, bool) error { return errRoleNamespacesNeedLinux }

func containEveryRoleCover(RoleCover, string, bool) error { return errRoleNamespacesNeedLinux }

func containWatchman(RoleCover, string, bool) (string, func(), error) {
	return "", nil, errRoleNamespacesNeedLinux
}

func mountAdminDir(string) error { return errRoleNamespacesNeedLinux }

func nestedReadStarter(*exec.Cmd) (func(), error) { return nil, errRoleNamespacesNeedLinux }
func watchmanStarter(*exec.Cmd) (func(), error)   { return nil, errRoleNamespacesNeedLinux }
