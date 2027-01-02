//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestComposedTaskCustodyLostReplyLive proves, on real Dispatch with two project daemons whose runtimes start
// real processes, that when the reply to a committed take is lost on its way back to the taking daemon, the
// retried take returns the same grant that Dispatch committed, Dispatch holds no other grant, and the task
// starts exactly once, of that attempt, on the taking team's daemon alone.
//
//nolint:paralleltest // The case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyLostReplyLive(t *testing.T) {
	liveCustodySelected(t)
	c := newLiveCustodyRig(t, "custody-lost-reply")
	source, open := c.openTask("Original task whose take loses its reply")
	c.gate.arm(liveCustodyTakeOf(source.Key), liveCustodyLoseReply, 1, 0)
	first := testwait.Receive(t, "the first team's daemon's answer to the take whose reply is lost", c.daemonTake(c.first, source.Key, open.Key))
	lost := c.await("the rig to drop Dispatch's reply to the first take", func(x liveCustodyExchange) bool {
		return liveCustodyTakeOf(source.Key)(x) && x.Gated && x.Done
	}, 1)[0]
	c.gate.disarm()
	var committed struct {
		Attempt string `json:"attempt"`
		TeamRun string `json:"team_run"`
	}
	if err := json.Unmarshal([]byte(lost.Answer), &committed); !lost.Received || err != nil || committed.Attempt == "" {
		t.Fatalf("Dispatch answered the take whose reply the rig dropped with %s HTTP %d %s (%v), want a committed grant", lost.Fate, lost.Status, lost.Answer, err)
	}
	if !lost.Cut {
		t.Fatalf("the rig did not cut the connection of the take %s whose reply it dropped: %s", lost.RequestID, lost.CutFailure)
	}
	t.Logf("the rig dropped Dispatch's grant %s to request %s; the first team's daemon answered HTTP %d %s (%v)",
		lost.Answer, lost.RequestID, first.status, first.body, first.err)
	state := c.custody(source.Key, open.Key)
	grant, ok := state.takeOf(lost.RequestID)
	if !ok || grant.Attempt != committed.Attempt || grant.TeamRun != c.first.run || state.Attempt != committed.Attempt || len(state.Attempts) != 1 {
		t.Fatalf("Dispatch holds %s as %+v after the lost reply, want the one committed grant %s of team run %s to request %s",
			source.Key, state, committed.Attempt, c.first.run, lost.RequestID)
	}
	retried := testwait.Receive(t, "the first team's daemon's answer to the retried take", c.daemonTake(c.first, source.Key, open.Key))
	t.Logf("the retried take answered HTTP %d %s (%v); the takes of %s at the rig: %+v",
		retried.status, retried.body, retried.err, source.Key, c.gate.seen(liveCustodyTakeOf(source.Key)))
	after := c.custody(source.Key, open.Key)
	for _, take := range after.Takes {
		if take.Attempt != committed.Attempt {
			t.Errorf("Dispatch committed the take %+v of %s after the lost reply, want only the grant %s", take, source.Key, committed.Attempt)
		}
	}
	if after.Attempt != committed.Attempt || len(after.Attempts) != 1 {
		t.Errorf("the retried take left %s as %+v, want the one committed grant %s", source.Key, after, committed.Attempt)
	}
	if retried.err != nil || retried.status != http.StatusOK || retried.taken.Attempt != committed.Attempt {
		t.Fatalf("the retried take of %s after the lost reply returned HTTP %d %s (%v), want the same grant %s",
			source.Key, retried.status, retried.body, retried.err, committed.Attempt)
	}
	c.requireOneStart("after the lost reply", c.first, c.second, source.Key, committed.Attempt, grant.Readiness)
	c.requireUnreleased("after the lost reply", source.Key, open.Key, c.custody(source.Key, open.Key), c.first)
}
