package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io/fs"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// ReadReviewFile returns the verified blob at name in the recorded review head, read from the
// shared object store of the workspace dir with the Git executable git, each Git started with start
// (reviewReaderRunner).
func ReadReviewFile(ctx context.Context, start procgroup.Starter, git, dir, head, name string) ([]byte, error) {
	if !reviewround.IsHead(head) {
		return nil, fmt.Errorf("review requires a full recorded commit ID, got %q", head)
	}
	if name == "." || !fs.ValidPath(name) || strings.ContainsRune(name, 0) {
		return nil, fmt.Errorf("invalid review file path %q: name a file by its slash-separated path from the repository root, with no empty, \".\" or \"..\" element", name)
	}
	run, err := reviewReaderRunner(start, git)
	if err != nil {
		return nil, err
	}
	store, err := openReviewObjectStore(ctx, run, dir)
	if err != nil {
		return nil, err
	}
	defer store.close()

	tree, err := store.rootTree(ctx, head)
	if err != nil {
		return nil, err
	}
	for {
		data, err := store.read(ctx, tree, "tree")
		if err != nil {
			return nil, err
		}
		part, rest, more := strings.Cut(name, "/")
		mode, oid, err := reviewTreeEntry(data, part)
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

func (store *reviewObjectStore) rootTree(ctx context.Context, head string) (string, error) {
	commit, err := store.read(ctx, head, "commit")
	if err != nil {
		return "", err
	}
	line, _, _ := bytes.Cut(commit, []byte{'\n'})
	root, ok := bytes.CutPrefix(line, []byte("tree "))
	if !ok || !reviewround.IsHead(string(root)) {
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

func nextReviewEntry(tree []byte) (path, mode, oid, rest []byte, err error) {
	const objectIDBytes = 20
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

func reviewTreeEntry(tree []byte, name string) (mode, oid string, err error) {
	for len(tree) > 0 {
		path, mode, oid, rest, err := nextReviewEntry(tree)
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
