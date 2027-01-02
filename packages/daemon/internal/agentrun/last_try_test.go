package agentrun_test

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun/agentruntest"
	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func TestOnlyTheFailureThatUsesUpTheNewTriesIsTheLastTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			return agentruntest.Overloaded()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		ends := r.daemon.ends()
		if got, want := len(ends), 1+r.settings.NewTries; got != want {
			t.Fatalf("the daemon got %d ends, want %d: %+v", got, want, ends)
		}
		for i, end := range ends[:len(ends)-1] {
			if end.LastTry || end.NextTry.IsZero() {
				t.Fatalf("end %d of %d says last try %t with the new try at %s, want a new try and no last try",
					i+1, len(ends), end.LastTry, end.NextTry)
			}
		}
		if last := ends[len(ends)-1]; last.Reason != launcherwire.EndReasonFailed || !last.LastTry || !last.NextTry.IsZero() {
			t.Fatalf("the last end = %+v, want a failed turn that says it is the last try and names no new try", last)
		}
	})
}

func TestAFailedTurnThatSavedAReportAtTheLimitIsNoLastTry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		runs := 0
		var key string
		r.agent.Play = func(turn *agentruntest.Turn) agentruntest.Outcome {
			turn.Show()
			if runs++; runs > r.settings.NewTries {
				key = r.save(report())
			}
			return agentruntest.Overloaded()
		}
		r.launch()
		r.turn("m1", "Do it.").next()
		pass(2 * time.Hour)
		ends := r.daemon.ends()
		if got, want := len(ends), 1+r.settings.NewTries; got != want {
			t.Fatalf("the daemon got %d ends, want %d: %+v", got, want, ends)
		}
		if last := ends[len(ends)-1]; len(last.Saved) != 1 || last.Saved[0] != key || last.LastTry || !last.NextTry.IsZero() {
			t.Fatalf("the last end = %+v, want the report %s with no new try and no last try: its answer decides what follows", last, key)
		}
	})
}
