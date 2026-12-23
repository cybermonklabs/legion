// Package workerbin installs the directory at the head of a host-run Legion agent's PATH, under a
// root directory: bin. Each script in bin execs the legion that installed it — the daemon's, for a
// tmux daemon's panes, and the operator's, for the controller `legion controller start` runs. Its
// legion launcher runs that legion, so an agent under root never reaches another `legion` on the
// PATH it inherits. Its git runs that legion's `legion git --after <bin>`, which adds a commit's
// Omp-Session and Legion-Role trailers and runs the next git on PATH after bin, a host's own git
// wrapper included. Its jj runs that legion's `legion jj --after <bin>`: it expands a command as jj
// does, through jj's aliases and ui.default-command, and before a `jj git push`, or a command that
// jj expands into one, it runs the push step, which sets the author of a commit the push sends from
// the commit's Legion-Role trailer, where its rules let it; then it runs the next jj on PATH after
// bin, a host's own jj wrapper included. Install writes no git where the first git on the inherited
// PATH is the image's own git wrapper, which hands a commit to `legion git` itself, and no jj where
// the next jj is the image's own jj wrapper, which expands each command itself and hands a push to
// `legion jj`.
// A pod installs nothing: the image carries its own git and jj wrappers in /opt/legion/bin.
// Standalone controllers still install their own gh wrapper for read-only multi-owner credentials.
// Worker launchers use stock gh instead.
package workerbin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// ImageGit is the image's git wrapper, packages/daemon/docker/git, the first git on a pod's PATH.
const ImageGit = "/opt/legion/bin/git"

// imageGit is ImageGit, or the stand-in a test points it at.
var imageGit = ImageGit

// ImageJJ is the image's jj wrapper, packages/daemon/docker/jj, the first jj on a pod's PATH.
const ImageJJ = "/opt/legion/bin/jj"

// imageJJ is ImageJJ, or the stand-in a test points it at.
var imageJJ = ImageJJ

// LauncherDir is root's bin: the directory of the legion launcher and the git and jj wrappers.
func LauncherDir(root string) string { return filepath.Join(root, "bin") }

// Install installs bin's scripts. Each execs legionExecutable, its path absolute and single-quoted
// (shellprefix.Literal): the legion launcher runs it as it is, git runs its
// `legion git --after <bin>` and jj its `legion jj --after <bin>`. It also removes a gh launcher
// left by an earlier Install so that it cannot shadow stock gh. path is the PATH the agents inherit.
// Install writes git unless the first executable git on path after bin is the image's wrapper
// (imageGit). That wrapper already hands a commit to `legion git`, and the image's jj wrapper
// refuses a push whose git is not it. Install writes jj unless the first executable jj on path,
// leaving out bin itself, is the image's jj wrapper (imageJJ), which already hands a push to
// `legion jj`, so the push step runs once. Where the image's wrapper is first, Install removes
// the script of that name an earlier run wrote. Where path holds no git, or no jj, at all, Install
// writes that script still, and it then fails when it runs, naming the program it lacks (exit
// 127). A tmux daemon passes its own executable and PATH at boot. A test may override that
// executable with overrides.paneLegion.
//
// modes is what a deployment whose panes run as a user of their own gives the directory and its
// scripts: 02750 and 0750 of that user's group, so a pane runs the wrappers its PATH leads with
// (installScript). The zero Modes, a deployment that names no pane user, is 0700, as the
// directory and its scripts have always been.
func Install(root, legionExecutable, path string, modes paneuser.Modes) error {
	return install(root, legionExecutable, path, modes, false)
}

// InstallController keeps the standalone controller's wrapper for its read-only owner bundle.
func InstallController(root, legionExecutable, path string) error {
	return install(root, legionExecutable, path, paneuser.Modes{}, true)
}

func install(root, legionExecutable, path string, modes paneuser.Modes, controller bool) error {
	if !filepath.IsAbs(legionExecutable) {
		return fmt.Errorf("legion launcher target %q is not an absolute path", legionExecutable)
	}
	bin, err := filepath.Abs(LauncherDir(root))
	if err != nil {
		return fmt.Errorf("resolve %s: %w", LauncherDir(root), err)
	}
	if !controller {
		if err := removeLegacyGh(bin, modes); err != nil {
			return fmt.Errorf("clean up the earlier gh launcher in %s: %w", bin, err)
		}
	}
	legion := shellprefix.Literal(legionExecutable)
	if err := installScript(bin, "legion", "#!/bin/sh\nexec "+legion+" \"$@\"\n", modes); err != nil {
		return err
	}
	if controller {
		if err := installScript(bin, "gh", "#!/bin/sh\nexec "+legion+" gh \"$@\"\n", modes); err != nil {
			return err
		}
	}
	if err := installWrapper(bin, legion, path, "git", imageGit, modes); err != nil {
		return err
	}
	return installWrapper(bin, legion, path, "jj", imageJJ, modes)
}

// installWrapper writes bin's script name (git, jj), which execs legion, quoted, as
// `legion <name> --after <bin>`, unless the first executable program of that name on path,
// leaving out bin itself, is the image's wrapper at image (imageGit, imageJJ): it then removes the
// script of that name an earlier Install wrote.
func installWrapper(bin, legion, path, name, image string, modes paneuser.Modes) error {
	if isImage(firstOnPath(path, name, bin), image) {
		return removeScript(bin, name)
	}
	return installScript(bin, name, "#!/bin/sh\nexec "+legion+" "+name+" --after "+shellprefix.Literal(bin)+" -- \"$@\"\n", modes)
}

// firstOnPath is the first executable program named name (git, jj) on path, leaving out each
// entry that is bin, or "" when there is none. It is the first of the programs that
// `legion <name> --after <bin>` chooses among (lookpath.Others), so Install reads the program
// that a pane's wrapper of that name would run.
func firstOnPath(path, name, bin string) string {
	if found, _ := lookpath.Others(path, name, bin); len(found) > 0 {
		return found[0].Path
	}
	return ""
}

// isImage is whether program is the image's wrapper at image (imageGit, imageJJ), by
// os.SameFile, so a link to it counts too.
func isImage(program, image string) bool {
	if program == "" {
		return false
	}
	found, err := os.Stat(program)
	if err != nil {
		return false
	}
	wrapper, err := os.Stat(image)
	return err == nil && os.SameFile(found, wrapper)
}

// removeScript removes bin's script name that an earlier Install wrote, where there is one.
func removeScript(bin, name string) error {
	if err := os.Remove(filepath.Join(bin, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the %s script of an earlier install: %w", name, err)
	}
	return nil
}

func removeLegacyGh(bin string, modes paneuser.Modes) error {
	parent, name := unix.AT_FDCWD, bin
	// A private state path may be reached via a link the operator configured.
	// With a separate pane user, the entire path is subject to the no-follow policy.
	if modes.Group() >= 0 {
		var err error
		parent, name, err = rolefile.OpenParent(bin, 0)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		defer rolefile.CloseWalked(parent)
	}
	dir, err := rolefile.OpenDirectory(parent, name, bin)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(dir)

	// Only the daemon may replace a name between inspection and unlink.
	uid := uint32(os.Geteuid())
	var directory, legacy unix.Stat_t
	if err := unix.Fstat(dir, &directory); err != nil {
		return err
	}
	if directory.Uid != uid || directory.Mode&0o022 != 0 {
		return nil
	}
	const nameGh = "gh"
	if err := unix.Fstatat(dir, nameGh, &legacy, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	const maxScriptSize = 32 << 10 // More than a shell-quoted PATH_MAX plus the script template.
	if legacy.Uid != uid || legacy.Nlink != 1 || legacy.Size > maxScriptSize ||
		(legacy.Mode != unix.S_IFREG|0o700 && legacy.Mode != unix.S_IFREG|0o750) {
		return nil
	}
	path := filepath.Join(bin, nameGh)
	file, err := rolefile.OpenRegular(dir, nameGh, path, unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer file.Close()
	body, err := rolefile.ReadBounded(file, path, maxScriptSize)
	if err != nil {
		return err
	}
	if !isLegacyGhScript(string(body)) {
		return nil
	}
	var current unix.Stat_t
	if err := unix.Fstatat(dir, nameGh, &current, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	if current.Dev != legacy.Dev || current.Ino != legacy.Ino || current.Mode != legacy.Mode ||
		current.Uid != legacy.Uid || current.Nlink != legacy.Nlink {
		return nil
	}
	if err := rolefile.Unlinkat(dir, nameGh, 0); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// Match the exact old Install output without executing it or resolving its old executable.
func isLegacyGhScript(script string) bool {
	quoted, ok := strings.CutPrefix(script, "#!/bin/sh\nexec ")
	if !ok {
		return false
	}
	quoted, ok = strings.CutSuffix(quoted, " gh \"$@\"\n")
	if !ok || len(quoted) < 3 || quoted[0] != '\'' || quoted[len(quoted)-1] != '\'' {
		return false
	}
	executable := strings.ReplaceAll(quoted[1:len(quoted)-1], `'\''`, "'")
	return filepath.IsAbs(executable) && !strings.ContainsRune(executable, 0) &&
		shellprefix.Literal(executable) == quoted
}

// Path makes root's bin the first entry of path, exactly once. A daemon started from an agent's
// shell can inherit its predecessor's directory; removing every occurrence keeps PATH from growing
// while keeping every other entry verbatim.
func Path(path, root string) string {
	launcher := LauncherDir(root)
	parts := filepath.SplitList(path)
	entries := []string{launcher}
	for _, entry := range parts {
		if entry != "" && entry != launcher {
			entries = append(entries, entry)
		}
	}
	return strings.Join(entries, string(filepath.ListSeparator))
}

// installScript writes one script into the launcher directory, replacing any earlier one
// atomically: it writes the script under a new hidden name beside it and renames it over the old
// one (paneuser.Modes.WriteFile), which holds the fork lock from the open to the close, since an
// agent runs the script by name off its PATH as soon as the rename lands. The directory is
// brought to the mode a pane enters it by at every install, and the script to the mode a pane
// runs it at before its rename, so a pane never finds one it cannot run: 02750 and 0750 of the
// pane user's group under a pane user (paneuser.Modes), and the 0700 Legion has always written
// without one.
func installScript(dir, name, contents string, modes paneuser.Modes) error {
	if err := modes.MakeDir(dir, modes.Dir()); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if err := modes.WriteFile(filepath.Join(dir, name), modes.Program(), contents); err != nil {
		return fmt.Errorf("write %s script: %w", name, err)
	}
	return nil
}
