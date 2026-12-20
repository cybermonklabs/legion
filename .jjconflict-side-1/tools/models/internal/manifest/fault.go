package manifest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// PatchRemovals names the paths a fault's patch deletes or renames away, from
// the output of git apply --summary -p1 <patch>. It writes " delete [mode
// <mode>] <path>" for a deletion and " rename <old> => <new> (<score>%)" for a
// rename, with the leading directories the two share written once, as
// "<dir>/{<old> => <new>}". The runner's fault tree and FaultWorkspace both
// leave these paths out of what they fill from the checkout.
func PatchRemovals(summary string) map[string]bool {
	removed := map[string]bool{}
	for line := range Lines(summary) {
		if name, ok := strings.CutPrefix(line, " delete mode "); ok {
			if _, name, ok = strings.Cut(name, " "); ok {
				removed[filepath.Clean(name)] = true
			}
		} else if name, ok := strings.CutPrefix(line, " delete "); ok {
			removed[filepath.Clean(name)] = true
		} else if names, ok := strings.CutPrefix(line, " rename "); ok {
			if end := strings.LastIndex(names, " ("); end >= 0 {
				names = names[:end]
			}
			shared := ""
			if open := strings.Index(names, "{"); open >= 0 && strings.HasSuffix(names, "}") {
				shared, names = names[:open], names[open+1:len(names)-1]
			}
			if old, _, ok := strings.Cut(names, " => "); ok {
				removed[filepath.Clean(shared+old)] = true
			}
		}
	}
	return removed
}

// FaultWorkspace reads the workspace a fault's patch, a repository-relative
// path, makes of w, by the rule the runner reads a fault's Go tree with:
// InTree over a tree that holds w's copy with the patch applied, filling each
// module it reaches that w did not from the checkout, without a path the
// patch removes (PatchRemovals). The walk reads nothing of a module but its
// go.mod and the links on the way, so this tree holds only those, the root
// go.work and the files the patch changes, and each fill copies of a
// directory only its go.mod and go.sum.
func (w GoWorkspace) FaultWorkspace(ctx context.Context, patch string) (GoWorkspace, error) {
	tree, err := os.MkdirTemp("", "model-fault-workspace-")
	if err != nil {
		return GoWorkspace{}, err
	}
	defer os.RemoveAll(tree)
	tree, err = filepath.EvalSymlinks(tree)
	if err != nil {
		return GoWorkspace{}, err
	}
	removed := map[string]bool{} // filled in once the patch is applied
	fill := pinFill(w.root, tree, removed)
	base := w
	paths := []string{"go.work"}
	for _, directory := range w.Directories {
		for _, name := range []string{"go.mod", "go.sum"} {
			read, err := base.Resolve(filepath.Join(directory, name))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return GoWorkspace{}, err
			}
			paths = append(paths, read)
		}
	}
	touched, err := PatchPaths(filepath.Join(w.root, patch))
	if err != nil {
		return GoWorkspace{}, err
	}
	for name, created := range touched {
		if !created {
			paths = append(paths, name)
		}
	}
	for _, name := range paths {
		if _, err := fill(name); err != nil {
			return GoWorkspace{}, err
		}
	}
	if err := base.CopyLinks(tree); err != nil {
		return GoWorkspace{}, err
	}
	full := filepath.Join(w.root, patch)
	if _, err := gitApply(ctx, tree, "-p1", full); err != nil {
		return GoWorkspace{}, err
	}
	summary, err := gitApply(ctx, tree, "--summary", "-p1", full)
	if err != nil {
		return GoWorkspace{}, err
	}
	for name := range PatchRemovals(summary) {
		removed[name] = true
	}
	return w.InTree(ctx, tree, fill)
}

func gitApply(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"apply"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git apply %s: %s", strings.Join(args, " "), OneLine(string(out)))
	}
	return string(out), nil
}

// pinFill copies a path from root into tree as the walk reads it: a link as a
// link, which it returns for the walk to follow, a file as a file, and of a
// directory only its go.mod and go.sum. It replaces nothing the tree holds
// and copies no path in skip, which names the paths a fault's patch removed
// once it is applied.
func pinFill(root, tree string, skip map[string]bool) func(string) ([]string, error) {
	var fill func(name string) ([]string, error)
	fill = func(name string) ([]string, error) {
		name = filepath.Clean(name)
		if skip[name] {
			return nil, nil
		}
		source, target := filepath.Join(root, name), filepath.Join(tree, name)
		info, err := os.Lstat(source)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		if info.IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return nil, err
			}
			var links []string
			for _, pin := range []string{"go.mod", "go.sum"} {
				more, err := fill(filepath.Join(name, pin))
				if err != nil {
					return nil, err
				}
				links = append(links, more...)
			}
			return links, nil
		}
		if _, err := os.Lstat(target); err == nil {
			return nil, nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			text, err := os.Readlink(source)
			if err != nil {
				return nil, err
			}
			return []string{name}, os.Symlink(text, target)
		}
		if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a regular file", name)
		}
		data, err := os.ReadFile(source)
		if err != nil {
			return nil, err
		}
		return nil, os.WriteFile(target, data, 0o600)
	}
	return fill
}
