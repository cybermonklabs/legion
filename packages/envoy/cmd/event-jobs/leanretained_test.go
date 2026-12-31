package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
)

func TestRetainedLaneRechecksMarkerAndHead(t *testing.T) {
	for _, fault := range []string{"missing ready marker", "changed HEAD"} {
		t.Run(fault, func(t *testing.T) {
			h := task3History(t, nil)
			t.Setenv(leanWorkSetting, t.TempDir())
			env, err := newWriterLeanEnvFromSettings(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := env.close(); err != nil {
					t.Error(err)
				}
			})
			read := &repoRead{dir: h.remote.work, repo: codeRepository{name: h.remote.work}}
			fixture := []byte("verified layer opens at the restore boundary")
			digest := task3Digest(fixture)
			resolved := resolvedLeanEnv{
				key: leanEnvKey{Toolchain: task3R24},
				entry: &leanRegistryEntry{
					Libraries: []string{"Quartz"}, Layer: digest,
					Image: "registry.example/fixture/image@" + digest,
				},
				toolchain: leanToolchain{Pin: task3R24, Dir: task3ToolchainDir(t, task3CLIConfig{})},
			}
			kept := env.keptTree(read, resolved, 0)
			dir, err := kept.create(syncProofDirectory)
			if err != nil {
				t.Fatal(err)
			}
			h.remote.git(env.work, nil, "clone", "--quiet", "--shared", "--no-checkout", "--", read.dir, dir)
			h.remote.git(dir, nil, "checkout", "--quiet", "--detach", h.base)
			tree := &leanTree{dir: dir, commit: h.base, key: resolved.key, kept: kept}
			if fault == "changed HEAD" {
				if err := tree.markReady(); err != nil {
					t.Fatal(err)
				}
				other := h.remote.commitOn(h.base, factsAt(1), "Move the fixture checkout", map[string]string{
					task3Witness: task3Clean,
				})
				h.remote.git(dir, nil, "checkout", "--quiet", "--detach", other)
			}
			env.treeRepo = read.dir + "\x00" + read.repo.name
			env.activeTrees[0] = tree
			var restores int
			env.openLayer = func(_ context.Context, _, layer string) (io.ReadCloser, string, error) {
				if layer != digest {
					t.Fatalf("opened an unexpected layer %s", layer)
				}
				restores++
				return nil, "", syscall.ENOSPC
			}
			got, err := env.treeAt(t.Context(), read, commitRead{Commit: h.base}, resolved)
			if got != nil || !errors.Is(err, syscall.ENOSPC) || restores != 1 {
				t.Fatalf("wanted a fresh restore after %s, got %d restores, tree %v and error %v", fault, restores, got, err)
			}
		})
	}
}

func TestRetainedLaneSyncsNewDirectoryEntries(t *testing.T) {
	work := t.TempDir()
	root := filepath.Join(work, "merge-proofs-trees")
	repo := filepath.Join(root, "repository")
	slot := filepath.Join(repo, "0")
	kept := &keptLeanTree{dir: slot}
	var synced []string
	_, err := kept.create(func(dir string) error {
		synced = append(synced, dir)
		return syncProofDirectory(dir)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(synced, []string{slot, repo, root, work}) {
		t.Fatalf("persist new directory entries from the slot through the kept work directory, got %v", synced)
	}
}
