package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTheControllerTickReadsNoBlockerOfAStartedIssue(t *testing.T) {
	t.Parallel()
	const blocker = "OTHR-1"
	pool := isolatedOutboxPool(t)
	client := &childrenListing{tickDispatch: &tickDispatch{}}
	client.tickDispatch.serve(dispatch.Issue{Key: blocker, Project: otherProject, Status: "in_progress", LastSeq: 1,
		UnmetBlockers: []string{}, UnmetKnown: true})
	client.serveChild("in_progress", startedParent, 1)
	w := tickRuntime(t, pool, client)
	seedStartedParent(t, pool, startedParent)
	seedTickMirror(t, pool, startedParent, "in_progress", 2, blocker)
	if slotted := tickSlotted(t, pool); !slices.Equal(slotted, []string{startedParent}) {
		t.Fatalf("slots = %v, want %s holding the one slot", slotted, startedParent)
	}
	if row := tickMirrored(t, pool)[startedParent]; !row.UnmetKnown || !slices.Equal(row.Unmet, []string{blocker}) {
		t.Fatalf("the mirror holds %s with unmet %v (reported %t), want Dispatch's report that %s is unfinished", startedParent, row.Unmet, row.UnmetKnown, blocker)
	}
	reads := func(key string) int {
		n := 0
		for _, asked := range client.asked() {
			if asked == key {
				n++
			}
		}
		return n
	}

	for tick := 1; tick <= 2; tick++ {
		w.applyControllerTick(context.Background(), time.Now().Add(time.Duration(tick)*time.Second))

		if got := reads(otherProjectChild); got != tick {
			t.Fatalf("after tick %d Dispatch was asked for %s, an open child of the started %s, %d times, want %d: one read on each tick",
				tick, otherProjectChild, startedParent, got, tick)
		}
		if got := reads(blocker); got != 0 {
			t.Fatalf("after tick %d Dispatch was asked for %s, which Dispatch reports %s waits on, %d times, want none: Dispatch judges the blockers, and the tick reads none",
				tick, blocker, startedParent, got)
		}
	}
}
