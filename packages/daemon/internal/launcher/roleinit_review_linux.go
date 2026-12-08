//go:build linux

package launcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"golang.org/x/sys/unix"
)

// ownReviewClone makes or refreshes the review clone dir of the issue whose workspace is issue,
// for the role LEGION_ROLE names, and then covers root, the volume's reviews directory, in the
// role's namespace with dir alone bound back under the cover (coverReviewDirs): the role sees and
// writes that clone on the volume, and no other clone under root, neither one there now nor one a
// role makes there later. The first compiled git and jj on PATH provision it
// (workspace.ProvisionReviewClone), never their wrappers, each started with a mount view of its own
// (reviewSetupStarter, built from root and dir) in the role's unprivileged user namespace
// (enterRoleUserNamespace). The clone must stand on the head the daemon gives it, or the start is
// refused. Once the clone is in place, the head ProvisionReviewClone read and checked in it goes to
// the pod's roles log, where a production check reads the commit of the clone. A start refused
// while its clone is made or brought to the head writes no such line, and the line shows that the
// clone was checked, not that the role started: the cover below and the start after it can still
// refuse. Provisioning makes a jj home in TMPDIR before any shim runs, so role-init first
// makes the scratch directories its environment names (podsafety.EnsureScratch), and a review role
// can be the first role on a new volume. Setup runs after the launcher answers the start and counts
// against the role's registration deadline.
func ownReviewClone(ctx context.Context, dir, issue string) error {
	role := claim.Role(os.Getenv("LEGION_ROLE"))
	what := fmt.Sprintf("%s's own clone", role)
	if role == claim.RoleReviewer {
		// The built-in reviewer's lines keep the words a check of the pod's roles log reads.
		what = "the reviewer's own clone"
	}
	request, err := workspace.ReviewRequestFor(dir, os.Getenv("LEGION_ISSUE"), role, os.Getenv("LEGION_DEFAULT_BRANCH"), os.Getenv(workspace.ReviewHeadEnv))
	if err != nil {
		return err
	}
	root, err := workspace.ReviewRootOf(issue)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	request.Log = func(line string) { fmt.Fprintln(os.Stderr, "role-init: "+what+": "+line) }
	tools := map[string]string{}
	for _, name := range []string{"git", "jj"} {
		if tools[name] = compiledOnPath(name); tools[name] == "" {
			return fmt.Errorf("%s: no compiled %s on PATH (%s)", what, name, os.Getenv("PATH"))
		}
	}
	if err := podsafety.EnsureScratch(os.Environ()); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	run := workspace.NewRunnerEntering(reviewSetupStarter(root, dir), workspace.CommandTimeout, tools, enterRoleUserNamespace(0))
	head, err := workspace.ProvisionReviewClone(ctx, run, request)
	if err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	// The line names the full commit, read in the clone itself after the check. Its shape is its
	// own: the refusal of a clone on another commit reads "stands on X, not on Y".
	request.Log(fmt.Sprintf("review clone %s verified at %s, the head under review, read in that clone", request.Dir, head))
	if err := coverReviewDirs(root, []string{dir}); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// reviewSetupStarter starts each git and jj that provisions own, a review role's clone under root,
// the volume's reviews directory, in a mount namespace of its own. The command's namespace is a
// copy of role-init's made while root is covered (coverReviewDirs), with only the directories a
// provision of own works in bound back (workspace.ReviewProvisionDirs): own where it stands, and
// own's temporary siblings. The selection reads what stands beside own at each start and nothing
// of the command, so no directory or argument of the command changes it. The command sees no other
// review role's clone or temporary sibling, and not the real parent: the parent is a directory of
// the cover's own, where a command that makes a clone in a sibling (git clone, jj git init) starts.
//
// role-init keeps its real view for ProvisionReviewClone's own mkdir, removals and rename, so its
// view is covered only while the command is cloned. Each cover has one owner, which takes it off
// again (uncoverReviews): coverReviewDirs takes off a cover it could not finish, and once it has
// finished one, this takes that cover off on every way out, whether the parent could not be made,
// the start failed or the command started. Where that fails after the command started, the command
// is killed and waited for, so no started command lacks its caller's wait. Neither takes off a
// mount it did not put on. The command keeps its own copy of the covered namespace after
// role-init's cover comes off, and so does a program the command leaves running.
// enterRoleUserNamespace has already set the command's unprivileged uid. role-init's first reap is
// in runRoleShim, after setup has waited for every command it started.
func reviewSetupStarter(root, own string) procgroup.Starter {
	return func(cmd *exec.Cmd) (func(), error) {
		dirs, err := workspace.ReviewProvisionDirs(own)
		if err != nil {
			return nil, err
		}
		if err := coverReviewDirs(root, dirs); err != nil {
			return nil, err
		}
		if err := mountPointBeneath(root, filepath.Dir(own), true, func(string) {}); err != nil {
			return nil, errors.Join(err, uncoverReviews(root))
		}
		cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWNS
		startErr := cmd.Start()
		if err := uncoverReviews(root); err != nil {
			if startErr == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
			}
			return nil, errors.Join(startErr, err)
		}
		return func() {}, startErr
	}
}

// coverReviews puts an empty filesystem of the role's own over root, the volume's reviews
// directory, making root first where no review role has yet. A link there is refused rather than
// followed: the cover would land on what it names and leave root itself uncovered.
func coverReviews(root string) error {
	if info, err := os.Lstat(root); err == nil && info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("cover %s: it is a link", root)
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("cover %s: %w", root, err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return fmt.Errorf("cover %s: %w", root, err)
	}
	if err := mountTmpfs(root, "size=1m,mode=0755"); err != nil {
		return fmt.Errorf("cover %s: %w", root, err)
	}
	return nil
}

// uncoverReviews takes off root the cover coverReviews put there, with every bind under it, so
// that root shows the volume's reviews directory again.
func uncoverReviews(root string) error {
	if err := unix.Unmount(root, unix.MNT_DETACH); err != nil {
		return fmt.Errorf("take the cover off %s: %w", root, err)
	}
	return nil
}

// coverReviewDirs puts over root the empty filesystem a write role's namespace puts there
// (coverReviews) and binds back under it only dirs, each at its own path. Each is opened before
// the cover goes on (openDirBeneath) and bound through that descriptor (descriptorPath), as
// bindRegularFileReadOnly binds a file: the bind is of the directory the walk opened, and no other
// name of it, of root or of the real parent stands in the namespace. The directories down to each
// under the cover are the cover's own (mountPointBeneath), so what is written beside a bound
// directory lands on the cover and never reaches the volume. The close-on-exec descriptors are
// closed once bound. A call that fails leaves no cover of its own on root: once its cover is on, a
// failure takes that cover off again with every bind under it (uncoverReviews), and the caller
// refuses the start rather than running a command on a view it did not finish.
func coverReviewDirs(root string, dirs []string) (err error) {
	fds := make([]int, 0, len(dirs))
	defer func() {
		for _, fd := range fds {
			_ = unix.Close(fd)
		}
	}()
	for _, dir := range dirs {
		rel, err := filepath.Rel(root, dir)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			return fmt.Errorf("the review directory %s is not under %s", dir, root)
		}
		fd, err := openDirBeneath(root, rel)
		if err != nil {
			return err
		}
		fds = append(fds, fd)
	}
	if err := coverReviews(root); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, uncoverReviews(root))
		}
	}()
	for i, dir := range dirs {
		if err := mountPointBeneath(root, dir, true, func(string) {}); err != nil {
			return fmt.Errorf("make the mount point of %s under the cover of %s: %w", dir, root, err)
		}
		if err := bindMount(descriptorPath(fds[i]), dir); err != nil {
			return fmt.Errorf("bind %s back under the cover of %s: %w", dir, root, err)
		}
	}
	return nil
}

// openDirBeneath is an O_PATH descriptor of the directory rel names under root, opened one
// component at a time and refused unless fstat of each descriptor reads a directory. The first
// step opens root by its absolute path from unix.AT_FDCWD (openEntryAt): it does not follow root's
// last component where that is a link, and it resolves root's leading components as any path is
// resolved, links included. Each component of rel is then opened from the descriptor of the one
// above it, without following a link (openEntryAt). So a link at root's last component or anywhere
// below root is refused, never followed. On a refusal it leaves no descriptor open.
func openDirBeneath(root, rel string) (int, error) {
	dir, path := unix.AT_FDCWD, ""
	for _, name := range append([]string{root}, strings.Split(rel, string(filepath.Separator))...) {
		path = filepath.Join(path, name)
		next, stat, err := openEntryAt(dir, name, path)
		if dir != unix.AT_FDCWD {
			_ = unix.Close(dir)
		}
		if err != nil {
			return -1, err
		}
		if kind := stat.Mode & unix.S_IFMT; kind != unix.S_IFDIR {
			_ = unix.Close(next)
			return -1, fmt.Errorf("%s: it is no directory (kind %#o), and a link there is not followed", path, kind)
		}
		dir = next
	}
	return dir, nil
}

// compiledOnPath is the first executable named name on PATH that is a compiled program
// (lookpath.Kind), "" when there is none: the image's own git and jj, behind its wrappers.
func compiledOnPath(name string) string {
	found, _ := lookpath.Others(os.Getenv("PATH"), name, "")
	for _, tool := range found {
		if _, compiled, err := lookpath.Kind(tool.Path); err == nil && compiled {
			return tool.Path
		}
	}
	return ""
}
