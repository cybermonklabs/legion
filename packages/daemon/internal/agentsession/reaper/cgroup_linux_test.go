package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// An instance is pinned by an open directory. A cgroup put in its place under the same path is a
// different instance, and so is a symbolic link put there, so a report can never be attributed to
// either. These need a real cgroup v2 delegation: Pin and Check require the kernel's own handle
// on a cgroup v2 filesystem, which no fake can give.
func TestPinnedInstanceRefusesAReplacedDirectory(t *testing.T) {
	t.Parallel()
	pinned := pinLeaf(t)
	if pinned.KernelID == 0 {
		t.Fatal("the pinned instance has no identity")
	}
	if err := pinned.Check(); err != nil {
		t.Fatalf("the pinned instance was refused while it was unchanged: %v", err)
	}
	root := filepath.Dir(pinned.path)
	moved := filepath.Join(root, filepath.Base(pinned.path)+"-moved")
	if err := os.Rename(pinned.path, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(moved) })
	if err := os.Mkdir(pinned.path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := pinned.Check(); !errors.Is(err, ErrInstanceChanged) {
		t.Fatalf("a replacement cgroup passed the pinned identity check: %v", err)
	}
}

// A symbolic link at the pinned path is a replacement, however it resolves.
func TestPinnedInstanceRefusesASymlinkReplacement(t *testing.T) {
	t.Parallel()
	pinned := pinLeaf(t)
	root := filepath.Dir(pinned.path)
	moved := filepath.Join(root, filepath.Base(pinned.path)+"-moved")
	if err := os.Rename(pinned.path, moved); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(moved) })
	if err := os.Symlink(moved, pinned.path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(pinned.path) })
	if err := pinned.Check(); !errors.Is(err, ErrInstanceChanged) {
		t.Fatalf("a symbolic link to the original cgroup passed the identity check: %v", err)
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
// labelled with a drain issued later. The refusal comes before the instance is read, so this
// needs no cgroup delegation.
func TestObserveNeedsItsChallengeFirst(t *testing.T) {
	t.Parallel()
	pinned := pinFake(t, fakeCgroup(t, "0"))
	if _, err := pinned.Observe(Challenge{}, 7, 11); !errors.Is(err, ErrNoChallenge) {
		t.Fatalf("an observation was made without a challenge: %v", err)
	}
}

// A challenged observation of a real leaf carries the challenge it was issued, the pinned
// instance, and the kernel's own emptiness.
func TestObservationReadsThePinnedLeaf(t *testing.T) {
	t.Parallel()
	pinned := pinLeaf(t)
	challenge := Challenge{DrainID: "d1", Cutoff: 9, Generation: 7, RequestSeq: 11, InstanceID: pinned.KernelID}
	got, err := pinned.Observe(challenge, 7, 11)
	if err != nil {
		t.Fatal(err)
	}
	if got.Challenge != challenge || !got.Empty || got.InstanceID != pinned.KernelID {
		t.Fatalf("observation %+v; want the challenge, empty, and the pinned instance %d", got, pinned.KernelID)
	}
}
