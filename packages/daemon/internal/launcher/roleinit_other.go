//go:build !linux

package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Other platforms refuse the launcher's multi-role mode rather than running a role unseparated.
var errRoleNamespacesNeedLinux = errors.New("launcher: a role's own namespaces need Linux")

func roleNamespaceAttr(bool) (*syscall.SysProcAttr, error) { return nil, errRoleNamespacesNeedLinux }

func roleInit(context.Context, RoleInitConfig) error { return errRoleNamespacesNeedLinux }

func sweepUserNamespace(*os.File) error { return errRoleNamespacesNeedLinux }

func endUnheldRoleInit(int) error { return errRoleNamespacesNeedLinux }

// A sweep that cannot contain its deletions deletes nothing.
func containDeletions(RoleCover, bool) error { return errRoleNamespacesNeedLinux }

// A read that cannot be contained is not made.
func containWorkspaceRead(RoleCover, string, bool) (string, error) {
	return "", errRoleNamespacesNeedLinux
}

func nestedReadStarter(*exec.Cmd) (func(), error) { return nil, errRoleNamespacesNeedLinux }
