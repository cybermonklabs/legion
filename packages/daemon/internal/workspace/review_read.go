package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

func ReadReviewFile(ctx context.Context, start procgroup.Starter, git, dir, commit, name string) ([]byte, error) {
	format, ok := reviewFormatOf(commit)
	if !ok {
		return nil, fmt.Errorf("review requires a full recorded commit ID, got %q", commit)
	}
	if name == "." || !fs.ValidPath(name) || strings.ContainsRune(name, 0) {
		return nil, fmt.Errorf("invalid review file path %q: name a file by its slash-separated path from the repository root, with no empty, \".\" or \"..\" element", name)
	}
	store, err := openReviewRead(ctx, start, git, dir, format)
	if err != nil {
		return nil, err
	}
	defer store.close()

	tree, err := store.rootTree(ctx, commit)
	if err != nil {
		return nil, err
	}
	for {
		data, err := store.read(ctx, tree, "tree")
		if err != nil {
			return nil, err
		}
		part, rest, more := strings.Cut(name, "/")
		mode, oid, err := reviewTreeEntry(data, part, store.format)
		if err != nil {
			return nil, fmt.Errorf("review path component %q in tree %s: %w", part, tree, err)
		}
		if !more {
			if !isReviewFileMode(mode) {
				return nil, fmt.Errorf("review path component %q is not a Git file", part)
			}
			return store.read(ctx, oid, "blob")
		}
		if mode != reviewTreeMode {
			return nil, fmt.Errorf("review path component %q is not a Git directory", part)
		}
		tree, name = oid, rest
	}
}

func ReadReviewPaths(ctx context.Context, start procgroup.Starter, git, dir, commit string) ([]byte, error) {
	format, ok := reviewFormatOf(commit)
	if !ok {
		return nil, fmt.Errorf("review requires a full recorded commit ID, got %q", commit)
	}
	store, err := openReviewRead(ctx, start, git, dir, format)
	if err != nil {
		return nil, err
	}
	defer store.close()

	root, err := store.rootTree(ctx, commit)
	if err != nil {
		return nil, err
	}
	if err := store.readReviewTrees(ctx, []string{root}, true); err != nil {
		return nil, err
	}
	result, err := store.gitOKBounded(ctx, store.own(), "", store.limits.patchBytes, "-c", "core.quotePath=false", "ls-tree", "-r", "--name-only", root)
	if errors.Is(err, errCommandStdoutTooLarge) {
		return nil, reviewTooLarge("the rendered listing's bytes", store.limits.patchBytes, "bytes")
	}
	if err != nil {
		return nil, fmt.Errorf("list the verified tree: %w", err)
	}
	return result.stdoutBytes, nil
}

func (store *reviewObjectStore) readReviewTrees(ctx context.Context, roots []string, write bool) error {
	walked := make(map[string]bool, len(roots))
	for _, root := range roots {
		walked[root] = true
	}
	for level := roots; len(level) != 0; {
		var next []string
		if err := store.readEach(ctx, "tree", level, write, func(i int, data []byte) error {
			entries, err := store.parseTree(level[i], data)
			for _, entry := range entries {
				if entry.mode == reviewTreeMode && !walked[entry.oid] {
					walked[entry.oid] = true
					next = append(next, entry.oid)
				}
			}
			return err
		}); err != nil {
			return err
		}
		level = next
	}
	return nil
}

func (store *reviewObjectStore) rootTree(ctx context.Context, head string) (string, error) {
	commit, err := store.read(ctx, head, "commit")
	if err != nil {
		return "", err
	}
	line, _, _ := bytes.Cut(commit, []byte{'\n'})
	root, ok := bytes.CutPrefix(line, []byte("tree "))
	if !ok || !store.format.valid(string(root)) {
		return "", fmt.Errorf("review commit %s has no valid root tree", head)
	}
	return string(root), nil
}

type reviewEntry struct {
	mode, oid string
}

const reviewTreeMode = "40000"

func isReviewFileMode(mode string) bool {
	switch mode {
	case "100644", "100755", "120000":
		return true
	}
	return false
}

func nextReviewEntry(tree []byte, format reviewFormat) (path, mode, oid, rest []byte, err error) {
	objectIDBytes := format.bytes
	header, rest, ok := bytes.Cut(tree, []byte{0})
	if !ok || len(rest) < objectIDBytes {
		return nil, nil, nil, nil, fmt.Errorf("truncated Git tree entry")
	}
	mode, path, ok = bytes.Cut(header, []byte{' '})
	if !ok || len(path) == 0 || bytes.IndexByte(path, '/') >= 0 {
		return nil, nil, nil, nil, fmt.Errorf("invalid Git tree entry")
	}
	return path, mode, rest[:objectIDBytes], rest[objectIDBytes:], nil
}

func reviewTreeEntry(tree []byte, name string, format reviewFormat) (mode, oid string, err error) {
	for len(tree) > 0 {
		path, mode, oid, rest, err := nextReviewEntry(tree, format)
		if err != nil {
			return "", "", err
		}
		if string(path) == name {
			return string(mode), hex.EncodeToString(oid), nil
		}
		tree = rest
	}
	return "", "", fs.ErrNotExist
}
