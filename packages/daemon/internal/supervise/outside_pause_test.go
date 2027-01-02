package supervise

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wakepace"
)

func TestAPausesReleaseJoinsAnOutsideEndsRelaunchToTheSecondQueueAndADeathsToTheFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		reading runtime.PodEndReading
		queue   wakepace.Queue
		line    string
	}{
		{name: "a charged death", queue: wakepace.First, line: "queue=message"},
		{name: "an end from outside the pod", reading: runtime.PodEndNotOurs, queue: wakepace.Second, line: "queue=other"},
	} {
		t.Run(row.name, func(t *testing.T) {
			h, flag := pauseHarness(t, queuedClaim(), pacedDeps(wakeRate))
			h.reach(StateWorking)
			flag.set(7)

			h.must(RuntimeObservation{Observation: runtime.Observation{
				Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now(), EndReading: row.reading,
			}})

			c := h.claim()
			if outside := row.reading == runtime.PodEndNotOurs; c.decidedFromOutside() != outside || c.chargedDeath() == outside {
				t.Fatalf("the claim reads decided from outside the pod %v and a charged death %v, want %v and %v",
					c.decidedFromOutside(), c.chargedDeath(), outside, !outside)
			}
			if waiting := h.m.View().WakeWaiting; waiting != nil || !h.armed(TimerPause) {
				t.Fatalf("the claim publishes wake %+v with the gate's stop armed %v, want the relaunch held by the pause's gate, in no pacing",
					waiting, h.armed(TimerPause))
			}
			firstAhead(h.deps.WakePace.Pacer, 1)
			flag.set(0)
			ran := len(h.logs.lines(WakeRanMessage, "claim="+string(h.token)))

			h.must(ResumePause{Claim: h.token, Pause: 7})

			place := h.m.view.Load().place
			if place == nil {
				t.Fatalf("the claim holds no place in the pacing after the release, want its relaunch waiting at one (wake %+v)", h.m.View().WakeWaiting)
			}
			if got := place.Queue(); got != row.queue {
				t.Fatalf("the released relaunch waits in the %s queue, want the %s queue", got, row.queue)
			}
			h.advanceToTurn(h.m)
			h.wantStarts(h.token, 2)
			if lines := h.logs.lines(WakeRanMessage, "claim="+string(h.token))[ran:]; len(lines) != 1 || !strings.Contains(lines[0], row.line) {
				t.Fatalf("the released relaunch wrote the wake lines %q, want one saying %s", lines, row.line)
			}
			if row.reading == runtime.PodEndNotOurs {
				h.wantNothingCharged("the released relaunch")
			}
			h.wantNoEnd()
		})
	}
}
