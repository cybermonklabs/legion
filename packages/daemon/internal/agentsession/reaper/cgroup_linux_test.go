package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// An instance is pinned by an open directory. A directory put in its place under the same path is
// a different instance, and so is a symbolic link put there, so a report can never be attributed
// to either.
func TestPinnedInstanceRefusesAReplacedDirectory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "session")
	if err := os.Rename(fakeCgroup(t, "0"), path); err != nil {
		t.Fatal(err)
	}
	pinned := pinFake(t, path)
	if pinned.KernelID == 0 {
		t.Fatal("the pinned instance has no identity")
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

// A symbolic link at the pinned path is a replacement, however it resolves.
func TestPinnedInstanceRefusesASymlinkReplacement(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "session")
	real := fakeCgroup(t, "0")
	if err := os.Rename(real, path); err != nil {
		t.Fatal(err)
	}
	pinned := pinFake(t, path)
	moved := filepath.Join(root, "moved")
	if err := os.Rename(path, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, path); err != nil {
		t.Fatal(err)
	}
	if err := pinned.Check(); !errors.Is(err, ErrInstanceChanged) {
		t.Fatalf("a symbolic link to the original directory passed the identity check: %v", err)
	}
}

// Empty reads the kernel's own answer through the pinned directory, never the path.
func TestEmptyReadsThePinnedDirectory(t *testing.T) {
	t.Parallel()
	busy := pinFake(t, fakeCgroup(t, "1"))
	if empty, err := busy.Empty(); err != nil || empty {
		t.Fatalf("a populated cgroup read empty=%v, %v", empty, err)
	}
	quiet := pinFake(t, fakeCgroup(t, "0"))
	if empty, err := quiet.Empty(); err != nil || !empty {
		t.Fatalf("an unpopulated cgroup read empty=%v, %v", empty, err)
	}
}

// Observe refuses to answer without a challenge, so a cached or pre-drain reading can never be
// labelled with a drain issued later.
func TestObserveNeedsItsChallengeFirst(t *testing.T) {
	t.Parallel()
	pinned := pinFake(t, fakeCgroup(t, "0"))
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
