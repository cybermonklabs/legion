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

const ImageGit = "/opt/legion/bin/git"

var imageGit = ImageGit

const ImageJJ = "/opt/legion/bin/jj"

var imageJJ = ImageJJ

func LauncherDir(root string) string { return filepath.Join(root, "bin") }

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

func installWrapper(bin, legion, path, name, image string, modes paneuser.Modes) error {
	if isImage(firstOnPath(path, name, bin), image) {
		return removeScript(bin, name)
	}
	return installScript(bin, name, "#!/bin/sh\nexec "+legion+" "+name+" --after "+shellprefix.Literal(bin)+" -- \"$@\"\n", modes)
}

func firstOnPath(path, name, bin string) string {
	if found, _ := lookpath.Others(path, name, bin); len(found) > 0 {
		return found[0].Path
	}
	return ""
}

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

func removeScript(bin, name string) error {
	if err := os.Remove(filepath.Join(bin, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove the %s script of an earlier install: %w", name, err)
	}
	return nil
}

func removeLegacyGh(bin string, modes paneuser.Modes) error {
	parent, name := unix.AT_FDCWD, bin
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
	const maxScriptSize = 32 << 10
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

func installScript(dir, name, contents string, modes paneuser.Modes) error {
	if err := modes.MakeDir(dir, modes.Dir()); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	if err := modes.WriteFile(filepath.Join(dir, name), modes.Program(), contents); err != nil {
		return fmt.Errorf("write %s script: %w", name, err)
	}
	return nil
}
