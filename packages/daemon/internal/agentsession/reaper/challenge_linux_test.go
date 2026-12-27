package reaper

import (
	"errors"
	"testing"
)

func challengeFor(i *Instance, drain string, generation, request, cutoff int64) Challenge {
	return Challenge{
		DrainID: drain, Cutoff: cutoff, Generation: generation,
		RequestSeq: request, InstanceID: i.KernelID,
	}
}

// A challenge names one instance. Two instances each refuse the other's challenge, so a drain
// issued for one cgroup can never settle a report about another. The refusal is decided before
// the instance is read, so this needs no cgroup delegation; the acceptance does, and is
// TestObservationReadsThePinnedLeaf.
func TestObserveRefusesAnotherInstancesChallenge(t *testing.T) {
	t.Parallel()
	first := pinFake(t, fakeCgroup(t, "0"))
	second := pinFake(t, fakeCgroup(t, "0"))
	if first.KernelID == second.KernelID {
		t.Fatalf("two instances share identity %d; the test cannot tell them apart", first.KernelID)
	}
	ours := challengeFor(first, "d1", 7, 11, 9)
	theirs := challengeFor(second, "d2", 7, 11, 9)
	if _, err := first.Observe(theirs, 7, 11); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("an instance accepted another instance's challenge: %v", err)
	}
	if _, err := second.Observe(ours, 7, 11); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("the other instance accepted the first's challenge: %v", err)
	}
}

// A challenge names one generation and one pending request.
func TestObserveRefusesAStaleGenerationOrRequest(t *testing.T) {
	t.Parallel()
	i := pinFake(t, fakeCgroup(t, "0"))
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

// The observation carries the cutoff the log issued, so an altered cutoff is a different
// observation and the log can reject it.
func TestObservationCarriesTheIssuedCutoff(t *testing.T) {
	t.Parallel()
	i := pinLeaf(t)
	issued := challengeFor(i, "d1", 7, 11, 9)
	got, err := i.Observe(issued, 7, 11)
	if err != nil {
		t.Fatal(err)
	}
	if got.Challenge.Cutoff != 9 {
		t.Fatalf("the observation carries cutoff %d, want the issued 9", got.Challenge.Cutoff)
	}
	altered := issued
	altered.Cutoff = 10
	if got.Challenge == altered {
		t.Fatal("an altered cutoff produced the same observation; the log could not tell them apart")
	}
}

// Production Pin refuses a directory that is not a cgroup v2 filesystem, so a fake can never be
// pinned outside the tests.
func TestPinRefusesANonCgroupDirectory(t *testing.T) {
	t.Parallel()
	if _, err := Pin(fakeCgroup(t, "0")); !errors.Is(err, ErrNotCgroup2) {
		t.Fatalf("production Pin accepted a directory that is not cgroup v2: %v", err)
	}
	if _, err := Pin(t.TempDir()); !errors.Is(err, ErrNotCgroup2) {
		t.Fatalf("production Pin accepted an ordinary directory: %v", err)
	}
}
