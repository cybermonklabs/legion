//go:build e2e

package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestComposedTaskCustodyNoConfirmationLive proves, on real Dispatch with two project daemons whose runtimes
// start real processes, that a daemon whose connection to Dispatch breaks before its launch confirmation
// starts no process while the confirmation is missing, and that the task starts exactly once, at the
// readiness it holds after the connection returns.
//
//nolint:paralleltest // The case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyNoConfirmationLive(t *testing.T) {
	liveCustodySelected(t)
	c := newLiveCustodyRig(t, "custody-no-confirmation")
	source, open := c.openTask("Original task whose launch confirmation never reaches Dispatch")
	c.gate.arm(liveCustodyConfirmationOf(source.Key), liveCustodyDisconnect, -1, 0)
	taken := c.daemonTake(c.first, source.Key, open.Key)
	cut := c.await("the rig to break the first launch confirmation", liveCustodyConfirmationOf(source.Key), 1)[0]
	testwait.WithinPolling(t, liveCustodyStartBound, testwait.Poll, "the daemon to retry the broken confirmation or start a process", func() bool {
		again := c.gate.seen(func(x liveCustodyExchange) bool {
			return liveCustodyConfirmationOf(source.Key)(x) && x.Attempt == cut.Attempt && x.Launch == cut.Launch && x.Done
		})
		return len(again) >= 2 || len(c.taskExecs(c.first.rig, source.Key)) != 0
	})
	c.settle("without the confirmation", source.Key)
	if started := c.sourceExecs(source.Key); len(started) != 0 {
		t.Errorf("the launch of %s started %d task processes without its confirmation (%s)", source.Key, len(started), liveCustodyTrace(started))
	}
	if saved, found := c.storedLaunch(c.first.rig, source.Key, open.Key, cut.Attempt); found && (saved.ProcessLocator != nil || saved.ProcessGeneration != 0) {
		t.Errorf("the daemon of %s bound its launch %+v of %s to a process without its confirmation", c.first.issue, saved, cut.Attempt)
	}
	state := c.custody(source.Key, open.Key)
	holder, ok := state.attemptOf(cut.Attempt)
	if state.Attempt != cut.Attempt || !ok || holder.TeamRun != c.first.run {
		t.Fatalf("Dispatch holds %s as %+v, want attempt %s of the first team, whose confirmation the rig broke", source.Key, state, cut.Attempt)
	}
	if len(holder.Launches) != 0 {
		t.Errorf("Dispatch recorded the launches %+v of %s, whose confirmation never reached it", holder.Launches, cut.Attempt)
	}
	c.requireUnreleased("without the confirmation", source.Key, open.Key, state, c.first)
	t.Logf("the rig broke the confirmations %+v", c.gate.seen(liveCustodyConfirmationOf(source.Key)))
	c.gate.disarm()
	answer := testwait.Receive(t, "the first team's daemon's answer to its take", taken)
	t.Logf("the first team's daemon answered its take with HTTP %d %s (%v)", answer.status, answer.body, answer.err)
	c.requireOneStart("after the connection returned", c.first, c.second, source.Key, cut.Attempt, state.Readiness)
	c.requireUnreleased("after the connection returned", source.Key, open.Key, c.custody(source.Key, open.Key), c.first)
}
