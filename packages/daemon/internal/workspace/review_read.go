package workspace

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
)

// ReadReviewFile returns the verified blob at name in the recorded review head.
func ReadReviewFile(ctx context.Context, git, dir, head, name string) ([]byte, error) {
	if !reviewround.IsHead(head) {
		return nil, fmt.Errorf("review requires a full recorded commit ID, got %q", head)
	}
	if name == "." || !fs.ValidPath(name) || strings.ContainsRune(name, 0) {
		return nil, fmt.Errorf("invalid review file path %q", name)
	}
	store, err := openReviewObjectStore(ctx, git, dir, "")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(store.metadata)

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
			switch mode {
			case "100644", "100755", "120000":
				return store.read(ctx, oid, "blob")
			default:
				return nil, fmt.Errorf("review path component %q is not a Git file", part)
			}
		}
		if mode != "40000" {
			return nil, fmt.Errorf("review path component %q is not a Git directory", part)
		}
		tree, name = oid, rest
	}
}

type reviewObjectStore struct {
	git, metadata, objects string
	repo                   ghrepo.Repository
}

func openReviewObjectStore(ctx context.Context, git, dir, tempDir string) (reviewObjectStore, error) {
	if !filepath.IsAbs(git) {
		return reviewObjectStore{}, fmt.Errorf("review needs an absolute Git executable")
	}
	workspace, err := layoutWorkspace(dir)
	if err != nil {
		return reviewObjectStore{}, err
	}
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return reviewObjectStore{}, err
	}
	gitDir := filepath.Join(workspace.Clone, ".git")
	objects := filepath.Join(gitDir, "objects")
	for _, path := range []string{gitDir, objects} {
		info, err := os.Lstat(path)
		if err != nil {
			return reviewObjectStore{}, err
		}
		if !info.IsDir() {
			return reviewObjectStore{}, fmt.Errorf("review object store path %q is not a directory", path)
		}
	}
	metadata, err := os.MkdirTemp(tempDir, "legion-review-read-")
	if err != nil {
		return reviewObjectStore{}, err
	}
	cmd := reviewGitCommand(ctx, git, metadata, "init", "--quiet", "--bare", "--template=", "--object-format=sha1", metadata)
	if err := cmd.Run(); err != nil {
		os.RemoveAll(metadata)
		return reviewObjectStore{}, fmt.Errorf("initialize review Git metadata: %w", err)
	}
	return reviewObjectStore{git: git, metadata: metadata, objects: objects, repo: workspace.Repo}, nil
}

func (store reviewObjectStore) objectCommand(ctx context.Context, args ...string) *exec.Cmd {
	argv := make([]string, 1, len(args)+1)
	argv[0] = "--git-dir=" + store.metadata
	cmd := reviewGitCommand(ctx, store.git, store.metadata, append(argv, args...)...)
	cmd.Env = append(cmd.Env, "GIT_OBJECT_DIRECTORY="+store.objects)
	return cmd
}

func (store reviewObjectStore) read(ctx context.Context, oid, kind string) ([]byte, error) {
	if !reviewround.IsHead(oid) {
		return nil, fmt.Errorf("invalid review %s object ID %q", kind, oid)
	}
	cmd := store.objectCommand(ctx, "cat-file", kind, oid)
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("read review %s %s: %w", kind, oid, err)
	}
	if err := verifyReviewObject(ctx, store.git, store.metadata, oid, kind, data); err != nil {
		return nil, err
	}
	return data, nil
}

func (store reviewObjectStore) rootTree(ctx context.Context, head string) (string, error) {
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

func nextReviewEntry(tree []byte) (name string, entry reviewEntry, rest []byte, err error) {
	const objectIDBytes = 20
	header, rest, ok := bytes.Cut(tree, []byte{0})
	if !ok || len(rest) < objectIDBytes {
		return "", reviewEntry{}, nil, fmt.Errorf("truncated Git tree entry")
	}
	mode, path, ok := bytes.Cut(header, []byte{' '})
	if !ok || len(path) == 0 || bytes.IndexByte(path, '/') >= 0 {
		return "", reviewEntry{}, nil, fmt.Errorf("invalid Git tree entry")
	}
	return string(path), reviewEntry{string(mode), hex.EncodeToString(rest[:objectIDBytes])}, rest[objectIDBytes:], nil
}

func reviewTreeEntry(tree []byte, name string) (mode, oid string, err error) {
	for len(tree) > 0 {
		path, entry, rest, err := nextReviewEntry(tree)
		if err != nil {
			return "", "", err
		}
		if path == name {
			return entry.mode, entry.oid, nil
		}
		tree = rest
	}
	return "", "", fs.ErrNotExist
}
