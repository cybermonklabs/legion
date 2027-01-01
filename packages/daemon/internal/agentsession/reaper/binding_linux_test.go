package reaper

import (
	"errors"
	"path/filepath"
	"testing"
)

// socketIn names a socket a test can restart a supervisor on, so a second reaper reads what the
// first left behind rather than starting empty.
func socketIn(t *testing.T, dir string) string {
	t.Helper()
	return filepath.Join(dir, "reap.sock")
}

// listenOn starts a supervisor on an exact socket, bound to a cgroup instance, and leaves closing
// it to the caller: a restart case must close the first itself, before the second starts.
func listenOn(t *testing.T, socket string, generation int64) *Supervisor {
	t.Helper()
	s, err := Listen(socket, generation)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(41, ""); err != nil {
		t.Fatal(err)
	}
	return s
}

// A drain's answer belongs to the challenge that produced it, and to no other.
//
// Hosted run 52098162537 caught the opposite: the reaper looked up its kept report by drain id
// alone and returned it with a nil error to an ask naming a different request. The caller then
// held, as the answer to request 4, the observation collected for request 3 — a relabelling of
// evidence, which is the one failure this binding exists to prevent, and it failed silently.
func TestADrainAnswersOnlyTheChallengeItWasAskedWith(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	leaf := pinLeaf(t)
	first := Challenge{DrainID: "d1", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: leaf.KernelID}

	seen, err := s.Report(leaf, first, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !seen.Empty {
		t.Fatalf("an empty leaf reported %+v; this case needs the terminal answer", seen)
	}
	again, err := s.Report(leaf, first, 7, 3)
	if err != nil {
		t.Fatalf("the identical challenge was refused its own kept answer: %v", err)
	}
	if again != seen {
		t.Fatalf("the same drain answered %+v then %+v; a retry must replay the first", seen, again)
	}

	// The same drain id, every other field equal, one request later.
	stale := first
	stale.RequestSeq = 4
	if _, err := s.Report(leaf, stale, 7, 4); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("a challenge for another request was answered with %v; want ErrChallengeBinding", err)
	}
	// And a different drain, asking about the same instance, is a question of its own.
	other := Challenge{DrainID: "d2", Cutoff: 11, Generation: 7, RequestSeq: 4, InstanceID: leaf.KernelID}
	if _, err := s.Report(leaf, other, 7, 4); err != nil {
		t.Fatalf("a distinct drain overlapping the first was refused: %v", err)
	}
}

// A reading that is not terminal settles nothing. The caller keeps one drain id per request —
// the log requires that — so freezing a populated reading would answer every later poll with the
// same crowded cgroup, and a group that emptied a moment later could never be seen to empty. That
// is what hung the hosted run's stop case for its whole 20 seconds.
func TestAPopulatedReadingIsNotFrozen(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := listenTest(t, dir, 7)
	leaf, stop := populatedLeaf(t)
	c := Challenge{DrainID: "d1", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: leaf.KernelID}

	busy, err := s.Report(leaf, c, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if busy.Empty {
		t.Fatal("a populated leaf read empty; this case needs the provisional answer")
	}
	stop()
	empty, err := s.Report(leaf, c, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if !empty.Empty {
		t.Fatal("the same drain kept answering populated after the leaf emptied")
	}
	frozen, err := s.Report(leaf, c, 7, 3)
	if err != nil || frozen != empty {
		t.Fatalf("the terminal answer was not replayed: %+v, %v", frozen, err)
	}
}

// The binding must survive the reaper, not merely the request. A reaper that crashed while a
// drain was still pending has written no report for it — only a terminal reading is kept — so if
// the binding lived with the report, the restarted reaper would have nothing to refuse a changed
// tuple with, and the stale ask would be answered with a fresh reading. The binding is therefore
// written at the first ask, before any answer exists.
func TestAPendingDrainKeepsItsBindingAcrossARestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	socket := socketIn(t, dir)
	leaf, stop := populatedLeaf(t)
	c := Challenge{DrainID: "d1", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: leaf.KernelID}

	first := listenOn(t, socket, 7)
	busy, err := first.Report(leaf, c, 7, 3)
	if err != nil {
		t.Fatal(err)
	}
	if busy.Empty {
		t.Fatal("this case needs a drain left pending, and the leaf read empty")
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	restarted := listenOn(t, socket, 7)
	stale := c
	stale.RequestSeq = 4
	if _, err := restarted.Report(leaf, stale, 7, 4); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("after a restart a changed tuple under a pending drain answered %v; want ErrChallengeBinding", err)
	}
	stop()
	empty, err := restarted.Report(leaf, c, 7, 3)
	if err != nil {
		t.Fatalf("the original challenge was refused after the restart: %v", err)
	}
	if !empty.Empty {
		t.Fatal("the restarted reaper did not take a fresh reading of the emptied leaf")
	}
	again, err := restarted.Report(leaf, c, 7, 3)
	if err != nil || again != empty {
		t.Fatalf("the terminal answer was not replayed byte for byte: %+v, %v", again, err)
	}
}

// The same rules, read through the reaper's own bookkeeping rather than a real cgroup, so they
// are proved on any machine. The observer is a stub: this case is about which asks reach an
// observation and which are refused, which is where the hosted defect lived.
func TestTheDrainBookkeepingBindsAndFreezesWithoutACgroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	socket := socketIn(t, dir)
	s := listenOn(t, socket, 7)
	c := Challenge{DrainID: "d1", Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: 41}
	reads := 0
	observe := func(empty bool) func() (Observation, error) {
		return func() (Observation, error) {
			reads++
			return Observation{Challenge: c, InstanceID: 41, Empty: empty}, nil
		}
	}
	if _, err := s.report(c, 7, 3, observe(false)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.report(c, 7, 3, observe(false)); err != nil {
		t.Fatal(err)
	}
	if reads != 2 {
		t.Fatalf("a populated reading was frozen: %d observations for two asks", reads)
	}
	stale := c
	stale.RequestSeq = 4
	if _, err := s.report(stale, 7, 4, observe(false)); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("a changed tuple under a pending drain answered %v; want ErrChallengeBinding", err)
	}
	if _, err := s.report(c, 7, 3, observe(true)); err != nil {
		t.Fatal(err)
	}
	before := reads
	settled, err := s.report(c, 7, 3, observe(true))
	if err != nil || reads != before {
		t.Fatalf("the terminal answer was re-observed rather than replayed: %+v, %v", settled, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// And the restart keeps both halves: the freeze and the binding.
	restarted := listenOn(t, socket, 7)
	t.Cleanup(func() { _ = restarted.Close() })
	replayed, err := restarted.report(c, 7, 3, observe(true))
	if err != nil || replayed != settled {
		t.Fatalf("the restarted reaper answered %+v, %v; want the kept %+v", replayed, err, settled)
	}
	if _, err := restarted.report(stale, 7, 4, observe(true)); !errors.Is(err, ErrChallengeBinding) {
		t.Fatalf("after the restart a changed tuple answered %v; want ErrChallengeBinding", err)
	}
}

func TestChallengeBindingSurvivesTheWire(t *testing.T) {
	text := ErrChallengeBinding.Error() + ": drain already answered for another request"
	err := named(text)
	if !errors.Is(err, ErrChallengeBinding) || err.Error() != text || RefusedBeforeFork(err) {
		t.Fatalf("decoded challenge refusal %v, want preserved binding error without a no-fork guarantee", err)
	}
	if errors.Is(named("transport: "+text), ErrChallengeBinding) {
		t.Fatal("transport error became a challenge refusal")
	}
}
