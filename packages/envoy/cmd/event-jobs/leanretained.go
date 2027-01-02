package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

// A writer keeps one checkout per clone and slot. The job holds its work lock
// while invalidating the marker, using the checkout, and marking it ready.
type keptLeanTree struct {
	dir      string
	identity string
}

func (e *leanEnv) keptTree(read *repoRead, resolved resolvedLeanEnv, slot int) *keptLeanTree {
	if e.keptTrees == "" {
		return nil
	}
	key, _ := json.Marshal(struct {
		Environment leanEnvKey
		Registry    *leanRegistryEntry
	}{resolved.key, resolved.entry})
	return &keptLeanTree{
		dir:      filepath.Join(e.keptTrees, fmt.Sprintf("%x", sha256.Sum256([]byte(read.dir))), strconv.Itoa(slot)),
		identity: fmt.Sprintf("%x", sha256.Sum256(key)),
	}
}

func (k *keptLeanTree) readyPath() string { return filepath.Join(k.dir, "ready") }

func (k *keptLeanTree) load(ctx context.Context, e *leanEnv, key leanEnvKey) (*leanTree, error) {
	if k == nil {
		return nil, nil
	}
	marker, err := os.ReadFile(k.readyPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	fields := strings.Fields(string(marker))
	if len(fields) != 2 || fields[0] != k.identity || !commitid.Valid(fields[1]) {
		return nil, nil
	}
	dir := filepath.Join(k.dir, "tree")
	head, err := e.git.gitOutput(ctx, dir, "rev-parse", "--verify", "HEAD")
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if leanDiskError(err) {
		return nil, err
	}
	if err != nil || strings.TrimSpace(string(head)) != fields[1] {
		return nil, nil
	}
	return &leanTree{dir: dir, key: key, kept: k}, nil
}

func (k *keptLeanTree) create(syncDirectory func(string) error) (string, error) {
	if err := os.RemoveAll(k.dir); err != nil {
		return "", err
	}
	dir := filepath.Join(k.dir, "tree")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	repoDir := filepath.Dir(k.dir)
	treeRoot := filepath.Dir(repoDir)
	// Persist the checkout entry and its ancestors before a read can publish ready.
	for _, parent := range []string{k.dir, repoDir, treeRoot, filepath.Dir(treeRoot)} {
		if err := syncDirectory(parent); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func (t *leanTree) invalidateReady() error {
	if t.kept == nil {
		return nil
	}
	if err := os.Remove(t.kept.readyPath()); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	return syncProofDirectory(t.kept.dir)
}

func (t *leanTree) markReady() error {
	if t.kept == nil {
		return nil
	}
	tmp, err := os.CreateTemp(t.kept.dir, ".ready-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = fmt.Fprintln(tmp, t.kept.identity, t.commit)
	if err := errors.Join(err, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), t.kept.readyPath()); err != nil {
		return err
	}
	return syncProofDirectory(t.kept.dir)
}
