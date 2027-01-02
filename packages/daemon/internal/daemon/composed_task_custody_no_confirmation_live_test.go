//go:build e2e

package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestComposedTaskCustodyNoConfirmationLive proves, on real Dispatch with two project daemons whose runtimes
// start real processes, that a daemon whose connection to Dispatch breaks before its launch confirmation
// starts and binds no process while the connection stays broken, and that the task starts exactly once,
// after its first confirmation that Dispatch answers, at the readiness it holds after the connection returns.
//
//nolint:paralleltest // The case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyNoConfirmationLive(t *testing.T) {
	liveCustodySelected(t)
	c := newLiveCustodyRig(t, "custody-no-confirmation")
	source, open := c.openTask("Original task whose launch confirmation never reaches Dispatch")
	confirmation := liveCustodyConfirmationOf(source.Key)
	c.gate.arm(confirmation, liveCustodyDisconnect, -1, 0)
	taken := c.daemonTake(c.first, source.Key, open.Key)
	cut := c.await("the rig to complete the cut of the first launch confirmation", func(x liveCustodyExchange) bool {
		return confirmation(x) && x.Done
	}, 1)[0]
	if !cut.Gated || !cut.Cut || cut.Received || cut.Status != 0 {
		t.Fatalf("the rig did not cut the first launch confirmation of %s before Dispatch: %+v", source.Key, cut)
	}
	c.settle("while the connection is cut", source.Key)
	if started := c.sourceExecs(source.Key); len(started) != 0 {
		t.Errorf("the launch of %s started %d task processes without its confirmation (%s)", source.Key, len(started), liveCustodyTrace(started))
	}
	for _, daemon := range []composedTeam{c.first, c.second} {
		for _, team := range []composedTeam{c.first, c.second} {
			for _, saved := range c.grantLaunches(daemon.rig, team.run, source.Key, open.Key) {
				if saved.ProcessLocator != nil || saved.ProcessGeneration != 0 {
					t.Errorf("the daemon of %s bound the launch %+v of %s to a process without its confirmation", daemon.issue, saved, source.Key)
				}
			}
		}
	}
	state := c.custody(source.Key, open.Key)
	holder, ok := state.attemptOf(cut.Attempt)
	if state.Attempt != cut.Attempt || !ok || holder.TeamRun != c.first.run {
		t.Fatalf("Dispatch holds %s as %+v, want attempt %s of the first team, whose confirmation the rig cut", source.Key, state, cut.Attempt)
	}
	if len(holder.Launches) != 0 {
		t.Errorf("Dispatch recorded the launches %+v of %s, whose confirmation never reached it", holder.Launches, cut.Attempt)
	}
	c.requireUnreleased("while the connection is cut", source.Key, open.Key, state, c.first)
	for _, broken := range c.gate.seen(confirmation) {
		if broken.Received || broken.Gated && broken.Done && !broken.Cut {
			t.Errorf("a launch confirmation of %s reached Dispatch or kept its connection while the rig cut them: %+v", source.Key, broken)
		}
	}
	c.gate.disarm()
	answer := testwait.Receive(t, "the first team's daemon's answer to its take", taken)
	t.Logf("the first team's daemon answered its take with HTTP %d %s (%v)", answer.status, answer.body, answer.err)
	started := c.requireOneStart("after the connection returned", c.first, c.second, source.Key, cut.Attempt, state.Readiness)
	saved, _ := c.storedLaunch(c.first.rig, source.Key, open.Key, cut.Attempt)
	answered := c.gate.seen(func(x liveCustodyExchange) bool {
		return confirmation(x) && x.Attempt == cut.Attempt && x.Launch == int64(saved.Launch) && !x.Gated && x.Received && x.Status/100 == 2
	})
	if len(answered) == 0 || !started.Started.After(answered[0].Answered) {
		t.Errorf("the daemon of %s started %s at %s, want it after Dispatch answered the first confirmation of its launch %d: %+v",
			c.first.issue, started, started.Started.Format(time.RFC3339Nano), saved.Launch, answered)
	}
	c.requireUnreleased("after the connection returned", source.Key, open.Key, c.custody(source.Key, open.Key), c.first)
}
