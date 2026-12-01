//go:build !linux

package launcher

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// A role's namespaces are Linux's: an issue pod's container runs the worker image, and the
// launcher's multi-role mode is that container's alone. Every other platform this binary is
// built for refuses it rather than running a role unseparated.
var errRoleNamespacesNeedLinux = errors.New("launcher: a role's own namespaces need Linux")

func roleNamespaceAttr(bool) (*syscall.SysProcAttr, error) { return nil, errRoleNamespacesNeedLinux }

func roleInit(context.Context, RoleInitConfig) error { return errRoleNamespacesNeedLinux }

// No microVM role runs here to sweep (roleNamespaceAttr refuses every role).
func sweepUserNamespace(*os.File) error { return errRoleNamespacesNeedLinux }

// No microVM role-init runs here to end (roleNamespaceAttr refuses every role).
func endUnheldRoleInit(int) error { return errRoleNamespacesNeedLinux }

// The deletions' own namespace is the same machinery, so it refuses the same way: a sweep that
// cannot contain its deletions deletes nothing (volumedelete.go).
func containDeletions(RoleCover, bool) error { return errRoleNamespacesNeedLinux }

// The launcher's workspace read runs only in a namespace of its own built the same way, so it
// refuses the same way: a read that cannot be contained is not made (workspaceread.go).
func containWorkspaceRead(RoleCover, string, bool) (string, error) {
	return "", errRoleNamespacesNeedLinux
}

func nestedReadStarter(*exec.Cmd) (func(), error) { return nil, errRoleNamespacesNeedLinux }
