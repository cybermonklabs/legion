package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// ReadReviewPullDiff compares the recorded head with its verified merge base.
// Use an incremental diff only when the previous head is a verified ancestor.
func ReadReviewPullDiff(ctx context.Context, git, dir, base, head, previous string) ([]byte, error) {
	store, err := openReviewObjectStore(ctx, git, dir, "")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(store.metadata)
	var origin string
	if previous != "" {
		if !reviewround.IsHead(previous) {
			return nil, fmt.Errorf("review needs a full previous commit ID, got %q", previous)
		}
		if ancestor, err := store.mergeBase(ctx, previous, head); err == nil && ancestor == previous {
			origin = ancestor
		}
	}
	if origin == "" {
		origin, err = store.mergeBase(ctx, base, head)
		if err != nil {
			return nil, err
		}
	}
	before, err := store.rootTree(ctx, origin)
	if err != nil {
		return nil, err
	}
	after, err := store.rootTree(ctx, head)
	if err != nil {
		return nil, err
	}
	var patch bytes.Buffer
	if err := store.diffTrees(ctx, &patch, "", before, after); err != nil {
		return nil, err
	}
	return patch.Bytes(), nil
}

func (store reviewObjectStore) treeEntries(ctx context.Context, oid string) (map[string]reviewEntry, error) {
	entries := make(map[string]reviewEntry)
	if oid == "" {
		return entries, nil
	}
	tree, err := store.read(ctx, oid, "tree")
	if err != nil {
		return nil, err
	}
	for len(tree) != 0 {
		name, entry, rest, err := nextReviewEntry(tree)
		if err != nil {
			return nil, fmt.Errorf("review tree %s: %w", oid, err)
		}
		if _, duplicate := entries[name]; duplicate {
			return nil, fmt.Errorf("review tree %s repeats %q", oid, name)
		}
		entries[name] = entry
		tree = rest
	}
	return entries, nil
}

func (store reviewObjectStore) diffTrees(ctx context.Context, patch *bytes.Buffer, prefix, before, after string) error {
	if before == after {
		return nil
	}
	old, err := store.treeEntries(ctx, before)
	if err != nil {
		return err
	}
	new, err := store.treeEntries(ctx, after)
	if err != nil {
		return err
	}
	for name := range old {
		if _, ok := new[name]; !ok {
			new[name] = reviewEntry{}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(new)) {
		a, b := old[name], new[name]
		if a == b {
			continue
		}
		var oldTree, newTree string
		if a.mode == "40000" {
			oldTree, a = a.oid, reviewEntry{}
		}
		if b.mode == "40000" {
			newTree, b = b.oid, reviewEntry{}
		}
		path := prefix + name
		if err := store.diffTrees(ctx, patch, path+"/", oldTree, newTree); err != nil {
			return err
		}
		if a != b {
			if err := store.diffFile(ctx, patch, path, a, b); err != nil {
				return fmt.Errorf("diff review path %q: %w", path, err)
			}
		}
	}
	return nil
}

func (store reviewObjectStore) diffFile(ctx context.Context, patch *bytes.Buffer, path string, before, after reviewEntry) error {
	a, b := reviewPatchPath("a/"+path), reviewPatchPath("b/"+path)
	fmt.Fprintf(patch, "diff --git %s %s\n", a, b)
	switch {
	case before.mode == "":
		fmt.Fprintf(patch, "new file mode %s\n", after.mode)
		a = os.DevNull
	case after.mode == "":
		fmt.Fprintf(patch, "deleted file mode %s\n", before.mode)
		b = os.DevNull
	case before.mode != after.mode:
		fmt.Fprintf(patch, "old mode %s\nnew mode %s\n", before.mode, after.mode)
	}
	if before.oid == after.oid {
		return nil
	}
	left, err := store.diffInput(ctx, "diff-before", before)
	if err != nil {
		return err
	}
	right, err := store.diffInput(ctx, "diff-after", after)
	if err != nil {
		return err
	}
	cmd := reviewGitCommand(ctx, store.git, store.metadata, "--no-pager", "diff", "--no-index", "--no-ext-diff", "--no-textconv", "--no-color", "--", left, right)
	out, err := cmd.Output()
	var exited *exec.ExitError
	if err != nil && (!errors.As(err, &exited) || exited.ExitCode() != 1 || len(exited.Stderr) != 0) {
		return fmt.Errorf("render verified file change: %w", err)
	}
	if at := bytes.Index(out, []byte("\n@@ ")); at >= 0 {
		fmt.Fprintf(patch, "--- %s\n+++ %s\n", a, b)
		patch.Write(out[at+1:])
	} else if bytes.Contains(out, []byte("\nBinary files ")) {
		fmt.Fprintf(patch, "Binary files %s and %s differ\n", a, b)
	} else if before.mode != "" && after.mode != "" && before.mode == after.mode {
		return fmt.Errorf("Git returned no change for distinct objects %s and %s", before.oid, after.oid)
	}
	return nil
}

func (store reviewObjectStore) diffInput(ctx context.Context, name string, entry reviewEntry) (string, error) {
	var data []byte
	switch entry.mode {
	case "":
		return os.DevNull, nil
	case "160000":
		data = []byte("Subproject commit " + entry.oid + "\n")
	case "100644", "100755", "120000":
		blob, err := store.read(ctx, entry.oid, "blob")
		if err != nil {
			return "", err
		}
		data = blob
	default:
		return "", fmt.Errorf("unsupported Git file mode %q", entry.mode)
	}
	return name, os.WriteFile(filepath.Join(store.metadata, name), data, 0o600)
}

func reviewPatchPath(path string) string {
	if strings.IndexFunc(path, func(r rune) bool { return r <= ' ' || r >= 127 || r == '"' || r == '\\' }) >= 0 {
		return strconv.QuoteToASCII(path)
	}
	return path
}
