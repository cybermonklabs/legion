package reaper

import (
	"errors"
	"testing"
)

// challengeFor is the challenge a log would issue for this instance at this generation and
// pending request.
func challengeFor(i *Instance, drain string, generation, request, cutoff int64) Challenge {
	return Challenge{
		DrainID: drain, Cutoff: cutoff, Generation: generation,
		RequestSeq: request, InstanceID: i.KernelID,
	}
}

// A challenge names one instance. Two live instances each refuse the other's challenge, so a
// drain issued for one cgroup can never settle a report about another.
func TestObserveRefusesAnotherInstancesChallenge(t *testing.T) {
	t.Parallel()
	first, err := Pin(fakeCgroup(t, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	second, err := Pin(fakeCgroup(t, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if first.KernelID == second.KernelID {
		t.Fatalf("two cgroups share kernel id %d; the test cannot tell them apart", first.KernelID)
	}
	ours := challengeFor(first, "d1", 7, 11, 9)
	theirs := challengeFor(second, "d2", 7, 11, 9)
	if _, err := first.Observe(ours, 7, 11); err != nil {
		t.Fatalf("an instance refused its own challenge: %v", err)
	}
	if _, err := first.Observe(theirs, 7, 11); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("an instance accepted another instance's challenge: %v", err)
	}
	if _, err := second.Observe(ours, 7, 11); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("the other instance accepted the first's challenge: %v", err)
	}
}

// A challenge names one generation and one pending request. An observer serving a different
// generation, or asked for a different request, refuses it.
func TestObserveRefusesAStaleGenerationOrRequest(t *testing.T) {
	t.Parallel()
	i, err := Pin(fakeCgroup(t, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = i.Close() })
	c := challengeFor(i, "d1", 7, 11, 9)
	if _, err := i.Observe(c, 8, 11); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("a challenge for generation 7 was used at generation 8: %v", err)
	}
	if _, err := i.Observe(c, 7, 12); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("a challenge for request 11 was used for request 12: %v", err)
	}
	stale := challengeFor(i, "d1", 7, 10, 9)
	if _, err := i.Observe(stale, 7, 11); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("a challenge for an older request settled the pending one: %v", err)
	}
}

// The kernel's own cgroup identity, not the directory inode alone, is what a report binds to.
func TestPinRecordsTheKernelCgroupIdentity(t *testing.T) {
	t.Parallel()
	i, err := Pin(fakeCgroup(t, "0"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = i.Close() })
	if i.KernelID == 0 {
		t.Fatal("the pinned instance has no kernel cgroup identity")
	}
	if err := i.Check(); err != nil {
		t.Fatalf("the pinned instance was refused while unchanged: %v", err)
	}
}
