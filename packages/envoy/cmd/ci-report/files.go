package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/gitblob"
)

func filesAt(dir, commit string) (notes.Set, error) {
	wd, err := os.Getwd()
	if err != nil {
		return notes.Set{}, fmt.Errorf("cannot be read: %w", err)
	}
	rel, err := filepath.Rel(wd, dir)
	if err != nil {
		return notes.Set{}, fmt.Errorf("cannot be read: %w", err)
	}
	prefix, err := runGit(nil, "rev-parse", "--show-prefix")
	if err != nil {
		return notes.Set{}, fmt.Errorf("cannot be read: %w", err)
	}
	at := path.Clean(strings.TrimSuffix(string(prefix), "\n") + filepath.ToSlash(rel))
	if at == ".." || strings.HasPrefix(at, "../") {
		return notes.Set{}, errors.New("is outside the checkout, so its files at the commit cannot be read")
	}
	tree, err := treeAt(commit, at)
	if err != nil {
		return notes.Set{}, err
	}
	listing, err := runGit(nil, "ls-tree", "--full-tree", "-z", "-l", tree)
	if err != nil {
		return notes.Set{}, fmt.Errorf("cannot be read: %w", err)
	}

	var set notes.Set
	var names, paths, blobs []string
	var refusals []error
	var listed int64
	for _, entry := range strings.Split(strings.TrimSuffix(string(listing), "\x00"), "\x00") {
		if entry == "" {
			continue
		}
		meta, name, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 {
			return set, fmt.Errorf("cannot be read: git ls-tree printed the entry %q", entry)
		}
		path := filepath.Join(dir, name)
		if kind := notes.GitKind(fields[1], fields[0]); !specgraph.IsFile(name, kind) {
			set.Rejected = append(set.Rejected, notes.Rejected{Path: path, Kind: kind})
			continue
		}
		size, err := strconv.ParseInt(fields[3], 10, 64)
		if err != nil {
			return set, fmt.Errorf("cannot be read: git ls-tree printed the size %q of %s", fields[3], path)
		}
		if err := notes.CheckSize(path, size); err != nil {
			refusals = append(refusals, err)
		}
		names, paths, blobs, listed = append(names, name), append(paths, path), append(blobs, fields[2]), listed+size
	}
	if err := notes.CheckSet(dir, len(names), listed); err != nil {
		return set, &notes.SizeRefusal{Held: len(names), Problems: []error{err}}
	}
	if len(refusals) > 0 {
		return set, &notes.SizeRefusal{Held: len(names), Problems: refusals}
	}

	contents, err := gitblob.Read(runGit, paths, blobs)
	if err != nil {
		return set, fmt.Errorf("cannot be read: %w", err)
	}
	set.Files = make(map[string][]byte, len(names))
	for i, name := range names {
		set.Files[name] = contents[i]
	}
	return set, nil
}

func treeAt(commit, at string) (string, error) {
	if at == "." {
		tree, err := runGit(nil, "rev-parse", "--verify", commit+"^{tree}")
		if err != nil {
			return "", fmt.Errorf("cannot be read: %w", err)
		}
		return strings.TrimSpace(string(tree)), nil
	}
	entry, err := runGit(nil, "--literal-pathspecs", "ls-tree", "--full-tree", "-z", commit, "--", at)
	if err != nil {
		return "", fmt.Errorf("cannot be read: %w", err)
	}
	if len(entry) == 0 {
		return "", notes.ErrNoDirectory
	}
	meta, name, ok := strings.Cut(strings.TrimSuffix(string(entry), "\x00"), "\t")
	fields := strings.Fields(meta)
	if !ok || len(fields) != 3 || name != at {
		return "", fmt.Errorf("cannot be read: git ls-tree printed the entry %q for %s", entry, at)
	}
	if kind := notes.GitKind(fields[1], fields[0]); kind != notes.KindDirectory {
		return "", fmt.Errorf("is a %s at %s, not a directory", kind, commit)
	}
	return fields[2], nil
}

func runGit(stdin io.Reader, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stdin, cmd.Stderr = stdin, &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
