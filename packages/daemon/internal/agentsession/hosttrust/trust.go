// Package hosttrust checks that a path and every component from a trusted root to it is owned by
// the expected user, not writable by group or others, and that every intermediate symbolic link
// resolves within the root under the same rules. The helper, the reaper and the NSS utilities are
// checked this way before they are executed.
package hosttrust

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// CheckPath checks that every component of path, from / down, is owned by owner, not writable by
// group or others, and resolves every symbolic link under the same rules.
func CheckPath(path string, owner uint32) error {
	return checkPathUnder("/", path, owner)
}

// CheckTree checks every entry of dir and its subdirectories with CheckPath.
func CheckTree(dir string, owner uint32) error {
	return checkTreeUnder("/", dir, owner)
}

func checkPathUnder(root, name string, owner uint32) error {
	if !filepath.IsAbs(root) || !filepath.IsAbs(name) {
		return fmt.Errorf("trusted paths must be absolute: %s", name)
	}
	root = filepath.Clean(root)
	relative := func(path string) (string, bool) {
		if root == string(filepath.Separator) {
			return strings.TrimPrefix(path, root), true
		}
		if path == root {
			return "", true
		}
		return strings.CutPrefix(path, root+string(filepath.Separator))
	}
	rel, ok := relative(name)
	if !ok {
		return fmt.Errorf("path %s is outside %s", name, root)
	}
	check := func(path string, info os.FileInfo) error {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != owner {
			return fmt.Errorf("%s is not owned by uid %d", path, owner)
		}
		if info.Mode()&os.ModeSymlink == 0 && info.Mode().Perm()&0o022 != 0 {
			return fmt.Errorf("%s is writable by group or others", path)
		}
		return nil
	}
	info, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", root, err)
	}
	if err := check(root, info); err != nil {
		return err
	}
	current := root
	parts := strings.Split(rel, string(filepath.Separator))
	links := 0
	for len(parts) != 0 {
		part := parts[0]
		parts = parts[1:]
		switch part {
		case "", ".":
			continue
		case "..":
			if current == root {
				return fmt.Errorf("path %s escapes %s", name, root)
			}
			current = filepath.Dir(current)
			continue
		}
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", next, err)
		}
		if err := check(next, info); err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink == 0 {
			current = next
			continue
		}
		links++
		if links > 40 {
			return fmt.Errorf("too many symbolic links resolving %s", name)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return fmt.Errorf("read symbolic link %s: %w", next, err)
		}
		if filepath.IsAbs(target) {
			relTarget, ok := relative(target)
			if !ok {
				return fmt.Errorf("symbolic link %s escapes %s", next, root)
			}
			current = root
			target = relTarget
		}
		parts = append(strings.Split(target, string(filepath.Separator)), parts...)
	}
	return nil
}

func checkTreeUnder(root, dir string, owner uint32) error {
	seen := make(map[string]bool)
	var visit func(string) error
	visit = func(path string) error {
		if err := checkPathUnder(root, path, owner); err != nil {
			return err
		}
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("resolve %s: %w", path, err)
		}
		if seen[resolved] {
			return nil
		}
		seen[resolved] = true
		info, err := os.Stat(path)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", path, err)
		}
		if !info.IsDir() {
			return nil
		}
		entries, err := os.ReadDir(path)
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		for _, entry := range entries {
			if err := visit(filepath.Join(path, entry.Name())); err != nil {
				return err
			}
		}
		return nil
	}
	return visit(dir)
}
