package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"strings"

	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// ReadReviewFile returns the verified blob at name in commit, the recorded review head or its base
// tip, read from the shared object store of the workspace dir with the Git executable git, each Git
// started with start (reviewReaderRunner), in commit's object format.
func ReadReviewFile(ctx context.Context, start procgroup.Starter, git, dir, commit, name string) ([]byte, error) {
	format, ok := commitid.FormatOf(commit)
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
		mode, oid, err := reviewTreeEntry(format, data, part)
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

// ReadReviewPaths lists every path of the tree of commit, the recorded review head or its base tip,
// one a line, as `git ls-tree -r --name-only` prints them with core.quotePath off: each file, and
// each submodule by its path, a path with a byte outside ASCII as its own bytes, which `legion
// review-read file` takes back as it is (Git still quotes one that holds a control character, `"`
// or `\`). Each tree is verified into the read's own object store (importTree), and Git lists them
// from there, its output stopped at reviewLimits.patchBytes. It reads the shared object store of
// the workspace dir with the Git executable git, each Git started with start (reviewReaderRunner),
// in commit's object format.
func ReadReviewPaths(ctx context.Context, start procgroup.Starter, git, dir, commit string) ([]byte, error) {
	format, ok := commitid.FormatOf(commit)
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
	if err := store.importTree(ctx, root); err != nil {
		return nil, err
	}
	result, err := store.gitOKBounded(ctx, store.own(), "", reviewLimits.patchBytes, "-c", "core.quotePath=false", "ls-tree", "-r", "--name-only", root)
	if errors.Is(err, errCommandStdoutTooLarge) {
		return nil, reviewTooLarge("the rendered listing's bytes", reviewLimits.patchBytes, "bytes")
	}
	if err != nil {
		return nil, fmt.Errorf("list the verified tree: %w", err)
	}
	return result.stdoutBytes, nil
}

// importTree verifies, into the read's own object store, the tree root and every tree under it, a
// level at a time, each tree once wherever it repeats; their entries count against the bound a
// diff's do (parseTree).
func (store *reviewObjectStore) importTree(ctx context.Context, root string) error {
	level, walked := []string{root}, map[string]bool{root: true}
	for len(level) != 0 {
		var next []string
		if err := store.readEach(ctx, "tree", level, true, func(i int, data []byte) error {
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
	if !ok || !store.isID(string(root)) {
		return "", fmt.Errorf("review commit %s has no valid root tree", head)
	}
	return string(root), nil
}

type reviewEntry struct {
	mode, oid string
}

// reviewTreeMode is the Git tree entry mode of a directory.
const reviewTreeMode = "40000"

// isReviewFileMode is whether a Git tree entry of mode is a file the reader reads as a blob: a
// regular or executable file, or a symbolic link.
func isReviewFileMode(mode string) bool {
	switch mode {
	case "100644", "100755", "120000":
		return true
	}
	return false
}

// nextReviewEntry is the first entry of tree, a tree object of format, and the entries after it:
// `<mode> <path>\0` and the entry's object ID, as many bytes as an ID of format holds.
func nextReviewEntry(format commitid.Format, tree []byte) (path, mode, oid, rest []byte, err error) {
	idBytes := format.HexLength() / 2
	header, rest, ok := bytes.Cut(tree, []byte{0})
	if !ok || len(rest) < idBytes {
		return nil, nil, nil, nil, fmt.Errorf("truncated Git tree entry")
	}
	mode, path, ok = bytes.Cut(header, []byte{' '})
	if !ok || len(path) == 0 || bytes.IndexByte(path, '/') >= 0 {
		return nil, nil, nil, nil, fmt.Errorf("invalid Git tree entry")
	}
	return path, mode, rest[:idBytes], rest[idBytes:], nil
}

func reviewTreeEntry(format commitid.Format, tree []byte, name string) (mode, oid string, err error) {
	for len(tree) > 0 {
		path, mode, oid, rest, err := nextReviewEntry(format, tree)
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
