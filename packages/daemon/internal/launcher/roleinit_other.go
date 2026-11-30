//go:build !linux

package launcher

import (
	"context"
	"errors"
	"os"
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
