package agentrun_test

// The window after a stopped turn that had a note in front and did not show it, by a tester of INFRA-8609.
// This file builds with and without the commit: it uses the note of a job that a stop ended.

import (
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
)

func djHidePlay(turn *agentruntest.Turn) agentruntest.Outcome {
	if strings.Contains(turn.Text(), "#HIDE#") {
		return turn.Hold()
	}
	return turn.Reply("Done.")
}

// djHiddenStopWithJob: a prompt that the program takes and does not show, a job that ends in its turn, a stop
// of that turn by a person, and then one more message.
func djHiddenStopWithJob(t *testing.T, r *rig) {
	t.Helper()
	answer := r.turn("m1", "[m1] Do it. #HIDE#").next()
	started, ok := answer.(launcherwire.TurnStarted)
	if !ok {
		t.Fatalf("m1 got %+v, want a started turn", answer)
	}
	r.jobEnds("job:c1", "The background command `c1` ended after your turn, with exit code 0. Its output:\n\nBGW1")
	wantStop(t, r.stopTurn(started.Turn).next(), launcherwire.StopOutcomeStopped)
	pass(time.Minute)
	r.turn("m2", "[m2] Go on.").next()
	pass(time.Minute)
	for i, prompt := range r.prompts() {
		t.Logf("DJDELAY %s prompt %d %q", t.Name(), i+1, prompt)
	}
}

func TestDJStoppedNoteAfterAStoppedHiddenTurnAndAJob(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r := withJobs(t)
		r.settings.Log = slog.New(slog.DiscardHandler)
		r.agent.Play = djHidePlay
		r.launch()
		r.stoppedTurn()
		pass(time.Minute)
		djHiddenStopWithJob(t, r)
	})
}
