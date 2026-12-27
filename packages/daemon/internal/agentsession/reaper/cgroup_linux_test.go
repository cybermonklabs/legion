package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// fakeCgroup is a directory shaped like a cgroup: the kernel's files this package reads and
// writes. It lets the observation's rules be tested without a delegated cgroup subtree.
func fakeCgroup(t *testing.T, populated string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cgroup.events"), []byte("populated "+populated+"\nfrozen 0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.kill"), nil, 0o200); err != nil {
		t.Fatal(err)
	}
	return dir
}

// An instance is pinned by an open directory, and its identity is that directory's inode. A
// directory put in its place under the same path is a different instance, so a report can never
// be attributed to it.
func TestPinnedInstanceRefusesAReplacedDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "session")
	if err := os.Rename(fakeCgroup(t, "0"), path); err != nil {
		t.Fatal(err)
	}
	pinned, err := Pin(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	if pinned.KernelID == 0 {
		t.Fatal("the pinned instance has no kernel identity")
	}
	if err := pinned.Check(); err != nil {
		t.Fatalf("the pinned instance was refused while it was unchanged: %v", err)
	}
	if err := os.Rename(path, filepath.Join(root, "moved")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fakeCgroup(t, "0"), path); err != nil {
		t.Fatal(err)
	}
	if err := pinned.Check(); !errors.Is(err, ErrInstanceChanged) {
		t.Fatalf("a replaced directory passed the pinned identity check: %v", err)
	}
}

// Empty reads the kernel's own answer through the pinned directory, never the path: a populated
// cgroup is not empty, and an unpopulated one is.
func TestEmptyReadsThePinnedDirectory(t *testing.T) {
	t.Parallel()
	busy, err := Pin(fakeCgroup(t, "1"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = busy.Close() })
	if empty, err := busy.Empty(); err != nil || empty {
		t.Fatalf("a populated cgroup read empty=%v, %v", empty, err)
	}
	quiet, err := Pin(fakeCgroup(t, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = quiet.Close() })
	if empty, err := quiet.Empty(); err != nil || !empty {
		t.Fatalf("an unpopulated cgroup read empty=%v, %v", empty, err)
	}
}

// An observation carries the challenge it was made under. Observe refuses to answer without one,
// so a cached or pre-drain reading can never be labelled with a drain issued later.
func TestObserveNeedsItsChallengeFirst(t *testing.T) {
	t.Parallel()
	pinned, err := Pin(fakeCgroup(t, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pinned.Close() })
	if _, err := pinned.Observe(Challenge{}, 7, 11); !errors.Is(err, ErrNoChallenge) {
		t.Fatalf("an observation was made without a challenge: %v", err)
	}
	challenge := Challenge{DrainID: "d1", Cutoff: 9, Generation: 7, RequestSeq: 11, InstanceID: pinned.KernelID}
	got, err := pinned.Observe(challenge, 7, 11)
	if err != nil {
		t.Fatal(err)
	}
	if got.Challenge != challenge || !got.Empty || got.InstanceID != pinned.KernelID {
		t.Fatalf("observation %+v; want the challenge, empty, and the pinned instance %d", got, pinned.KernelID)
	}
}
