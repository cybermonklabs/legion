//go:build !linux

package launcher

import (
	"context"
	"errors"
	"os/exec"
	"syscall"
)

// A role's namespaces are Linux's: an issue pod's container runs the worker image, and the
// launcher's multi-role mode is that container's alone. Every other platform this binary is
// built for refuses it rather than running a role unseparated.
var errRoleNamespacesNeedLinux = errors.New("launcher: a role's own namespaces need Linux")

func roleNamespaceAttr() (*syscall.SysProcAttr, error) { return nil, errRoleNamespacesNeedLinux }

func roleInit(context.Context, RoleInitConfig) error { return errRoleNamespacesNeedLinux }

// The deletions' own namespace is the same machinery, so it refuses the same way: a sweep that
// cannot contain its deletions deletes nothing (volumedelete.go), and a pack of the clone's refs
// that cannot contain its git starts none (packrefs.go).
func containDeletions(RoleCover) error { return errRoleNamespacesNeedLinux }

// The launcher's workspace read runs only in a namespace of its own built the same way, so it
// refuses the same way: a read that cannot be contained is not made (workspaceread.go).
func containWorkspaceRead(RoleCover, string) (string, error) { return "", errRoleNamespacesNeedLinux }

func nestedReadStarter(*exec.Cmd) (func(), error) { return nil, errRoleNamespacesNeedLinux }
