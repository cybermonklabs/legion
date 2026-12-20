package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// c-unrecorded-replay's nak path, through startDaemon and its consumer, with no hold in any
// transaction: the opened of a pull request the daemon does not record is held at the start of
// its first apply until a dequeue of the same pull request (then a close, then a person's review)
// is stored after it, and that apply then fails, so the consumer naks the opened with its delay
// and handles the next message: the dequeue finds the pull request unrecorded and is kept. On its
// redelivery the opened records the pull request and applies the kept fact after it, in its own
// transaction, so the final record is the two applied in stream order: the issue, in merging at
// the pull request's head, holds the dequeue's merge-queue read; the pull request ends closed; the
// review decides the round. The facts apply in that order (the apply hook), and nothing stays kept.
//
// The minute line's count of the kept fact (counted once, in the minute it is kept) lands with
// C3's TakeApplied, which this head does not have (plan §7, step 2), so this run does not read it.
//
// Control: let a fact of a pull request the daemon does not record write nothing, as main does, or
// keep it and never apply it, and each run ends with the fact lost.
func TestAFactNakedBehindItsOpenedIsKeptAndApplied(t *testing.T) {
	t.Parallel()
	b := newReplayBoot(t)
	kinds := []string{"dequeue", "close", "review"}
	rows := map[string]*replayRow{}
	for _, kind := range kinds {
		spec := replayMatrixSpec("opened", kind, false, true)
		spec.name = kind
		rows[kind] = b.row(spec)
	}
	b.boot(nil)
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			r := rows[kind]
			r.runs(t)
			opened, fact := r.eventID("opened"), r.eventID(kind)
			first := r.holdThenFail(replayIsEvent(opened))
			again := r.hold("before", replayIsEvent(opened))
			r.publishKind("opened", "")
			first.awaitReached(t, "the opened's first apply")
			r.publishKind(kind, "")
			first.free()
			r.awaitMark("github", fact)
			again.awaitReached(t, "the opened's redelivery")
			if !r.keptOnRead(fact) {
				t.Fatalf("the %s did not read #%d unrecorded: the order this test is of did not happen", kind, r.number)
			}
			if got, want := r.kept(), []string{replayKeptKind[kind]}; !slices.Equal(got, want) {
				t.Fatalf("kept facts of #%d before the opened's redelivery = %v, want %v", r.number, got, want)
			}
			again.free()
			r.awaitMark("github", opened)
			r.settle()
			replayCheckRule(t, r, "opened", kind, false)
			if got, want := r.applies(), []string{"opened", replayApplyName(replayFactOfKind(kind))}; !slices.Equal(got, want) {
				t.Fatalf("the facts applied in order %q, want %q: the kept %s after the opened that records #%d", got, want, kind, r.number)
			}
		})
	}
	t.Logf("the nak boot: boot %s: %s", b.bootTook.Round(time.Millisecond), replayRowTimes(b.rows))
}

// replayFactOfKind is a fact of matrix kind, for the name the apply hook gives it.
func replayFactOfKind(kind string) intake.Fact {
	switch kind {
	case "dequeue":
		return intake.PullRequestDequeued{}
	case "close":
		return intake.PullRequestClosed{}
	case "merge":
		return intake.PullRequestMerged{}
	case "review":
		return intake.PullRequestReview{}
	}
	return nil
}
