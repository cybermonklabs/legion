package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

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
