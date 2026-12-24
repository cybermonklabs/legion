package workerbin

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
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
	legion := shellprefix.Literal(legionExecutable)
	if err := installScript(bin, "legion", "#!/bin/sh\nexec "+legion+" \"$@\"\n", modes); err != nil {
		return err
	}
	if controller {
		if err := installScript(bin, "gh", "#!/bin/sh\nexec "+legion+" gh \"$@\"\n", modes); err != nil {
			return err
		}
	} else if err := installScript(bin, "gh", "#!/bin/sh\nexec "+legion+" gh-gate --after "+shellprefix.Literal(bin)+" -- \"$@\"\n", modes); err != nil {
		return err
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
