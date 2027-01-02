package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

// A14 of the review of #21747: the quiet decision takes a report of the controller's ordered agent run under its key,
// the controller's claim token, as it takes an issue agent's under its issue: the quiet timer of that key runs; a run
// of another generation than the ordered one holds the controller awake.
//
// Control (run first): a key of the controller's claim read as an issue's (runtime.QuietKey giving token.Issue())
// names no actor, the timer never runs, and the case fails.
func TestTheQuietDecisionTakesTheControllersOrderedRunUnderItsClaimToken(t *testing.T) {
	t.Parallel()
	token := claim.ControllerToken("legion")
	runs := &taskwayRuns{runs: taskway.NewRegistry()}
	runs.runs.Ordered(token, taskway.Run{Generation: 3, PodUID: "pod-controller"})
	d := quiet.New(quiet.Config{Sleeper: fake.NewRuntime(), Timers: &quiettest.ManualTimers{}, Log: quietLogger()})
	t.Cleanup(d.Close)
	if err := d.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	runs.setQuiet(d, nil)
	child := shimwire.LauncherChild{Generation: 3, PID: 40, Agent: &shimwire.LauncherAgent{Session: "ses_controller", Conversation: "conv"}}
	runs.quietTold(token, "pod-controller", 1, child)
	if !d.Armed(string(token)) {
		t.Fatalf("after the report of the controller's ordered run the quiet timer of %s does not run, want it armed", token)
	}
	other := child
	other.Generation = 2
	runs.quietTold(token, "pod-controller", 2, other)
	if d.Armed(string(token)) {
		t.Error("the quiet timer of the controller runs after its launcher reported a run the daemon did not order, want it stopped")
	}
}
