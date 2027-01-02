//go:build e2e

package daemon

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestComposedTaskCustodyLive proves, on real Dispatch with two project daemons whose runtimes start real
// processes, that two teams racing to take one open task of a backlogged issue commit exactly one grant
// and start exactly one process, the losing daemon starting nothing, and that a take whose required pass
// is revoked after its claimant read it starts nothing until readiness returns: then the team that holds
// the task starts it, and where nobody holds it, the other team takes it and starts it. No grant is released.
//
//nolint:paralleltest // Each case owns its Dispatch, NATS server and evidence directory.
func TestComposedTaskCustodyLive(t *testing.T) {
	liveCustodySelected(t)
	t.Run("race", liveCustodyRace)
	t.Run("readiness-held", liveCustodyReadinessHeld)
	t.Run("readiness-unheld", liveCustodyReadinessUnheld)
}

func liveCustodyRace(t *testing.T) {
	c := newLiveCustodyRig(t, "custody-race")
	source, open := c.openTask("Original backlog task that two teams race to take")
	c.gate.arm(liveCustodyTakeOf(source.Key), liveCustodyHold, 2, 2)
	teams := []composedTeam{c.first, c.second}
	answers := make([]<-chan liveCustodyTake, len(teams))
	for i, team := range teams {
		answers[i] = c.daemonTake(team, source.Key, open.Key)
	}
	takes := c.await("both daemons' takes of "+source.Key+" to be answered after the barrier", func(x liveCustodyExchange) bool {
		return liveCustodyTakeOf(source.Key)(x) && x.Done
	}, 2)
	c.gate.disarm()
	for _, x := range takes {
		t.Logf("Dispatch answered the take %s of team run %s at readiness %d (%s) with HTTP %d %s",
			x.RequestID, x.TeamRun, x.Readiness, x.Fate, x.Status, x.Answer)
	}
	if takes[0].TeamRun == takes[1].TeamRun || !takes[0].Gated || !takes[1].Gated {
		t.Fatalf("race: the barrier did not hold one take of each team (%+v, %+v)", takes[0], takes[1])
	}
	for _, x := range takes {
		if !x.Received {
			t.Fatalf("race: the raced take %s of team run %s got no answer from Dispatch (%s %s)", x.RequestID, x.TeamRun, x.Fate, x.Failure)
		}
	}
	replies := map[string]liveCustodyTake{}
	for i, team := range teams {
		reply := testwait.Receive(t, "the daemon's answer to the take of "+team.issue, answers[i])
		t.Logf("the daemon of %s answered its take of %s with HTTP %d %s (%v)", team.issue, source.Key, reply.status, reply.body, reply.err)
		replies[team.run] = reply
	}
	state := c.custody(source.Key, open.Key)
	var grants []liveCustodyTakeRecord
	for _, x := range takes {
		if take, ok := state.takeOf(x.RequestID); ok {
			grants = append(grants, take)
		}
	}
	if len(grants) != 1 || len(state.Attempts) != 1 || state.Attempt != grants[0].Attempt {
		t.Fatalf("race: Dispatch committed %d grants of %s for the two raced requests (%+v), want exactly one; custody %+v",
			len(grants), source.Key, grants, state)
	}
	winner, loser := c.first, c.second
	if grants[0].TeamRun == c.second.run {
		winner, loser = c.second, c.first
	}
	if reply := replies[winner.run]; reply.status != http.StatusOK || reply.taken.Attempt != grants[0].Attempt {
		t.Errorf("race: the daemon of %s answered HTTP %d %s, want the committed grant %s", winner.issue, reply.status, reply.body, grants[0].Attempt)
	}
	if reply := replies[loser.run]; reply.status == http.StatusOK {
		t.Errorf("race: the daemon of %s answered HTTP 200 %s, but Dispatch committed the grant to %s", loser.issue, reply.body, winner.issue)
	}
	c.requireOneStart("race", winner, loser, source.Key, grants[0].Attempt, grants[0].Readiness)
	c.requireUnreleased("race", source.Key, open.Key, c.custody(source.Key, open.Key), winner)
}

func liveCustodyReadinessHeld(t *testing.T) {
	c := newLiveCustodyRig(t, "custody-readiness-held")
	source, open := c.openTask("Original task whose holder loses its required pass before the launch")
	c.gate.arm(liveCustodyConfirmationOf(source.Key), liveCustodyHold, 1, 0)
	taken := c.daemonTake(c.first, source.Key, open.Key)
	held := c.await("the first team's launch confirmation to reach the rig's hold", liveCustodyConfirmationOf(source.Key), 1)[0]
	before := c.custody(source.Key, open.Key)
	if holder, ok := before.attemptOf(before.Attempt); !ok || holder.TeamRun != c.first.run || held.Attempt != before.Attempt {
		t.Fatalf("readiness-held: the first team does not hold %s before its pass is revoked: %+v, held confirmation %+v", source.Key, before, held)
	}
	c.revoke(source)
	revoked := c.custody(source.Key, open.Key)
	if revoked.Attempt != before.Attempt || revoked.Readiness <= held.Readiness {
		t.Fatalf("readiness-held: the revoked pass left %s as %+v, want attempt %s at a readiness after %d", source.Key, revoked, before.Attempt, held.Readiness)
	}
	c.gate.disarm()
	stale := c.await("Dispatch's answer to the held launch confirmation", func(x liveCustodyExchange) bool {
		return x.Seq == held.Seq && x.Done
	}, 1)[0]
	if !stale.Received {
		t.Fatalf("readiness-held: the held launch confirmation %d of attempt %s got no answer from Dispatch (%s %s)", stale.Launch, stale.Attempt, stale.Fate, stale.Failure)
	}
	answer := testwait.Receive(t, "the first team's daemon's answer to its take", taken)
	t.Logf("Dispatch answered launch %d of attempt %s confirmed at readiness %d with HTTP %d %s; the daemon answered its take with HTTP %d %s (%v)",
		stale.Launch, stale.Attempt, stale.Readiness, stale.Status, stale.Answer, answer.status, answer.body, answer.err)
	c.settle("readiness-held: before readiness returned", source.Key)
	if started := c.sourceExecs(source.Key); len(started) != 0 {
		t.Fatalf("readiness-held: the stale take of %s started %d task processes before readiness returned (%s)", source.Key, len(started), liveCustodyTrace(started))
	}
	c.requireUnreleased("readiness-held: before readiness returned", source.Key, open.Key, c.custody(source.Key, open.Key), c.first)
	c.home.approve(source.PrimaryArtifactID)
	restored := c.readinessReturned(source.Key, open.Key, revoked.Readiness)
	c.requireOneStart("readiness-held: after readiness returned to the holder", c.first, c.second, source.Key, held.Attempt, restored)
	c.requireUnreleased("readiness-held: after readiness returned to the holder", source.Key, open.Key, c.custody(source.Key, open.Key), c.first)
}

func liveCustodyReadinessUnheld(t *testing.T) {
	c := newLiveCustodyRig(t, "custody-readiness-unheld")
	source, open := c.openTask("Original task whose required pass is revoked before the first take lands")
	c.gate.arm(liveCustodyTakeOf(source.Key), liveCustodyHold, 1, 0)
	first := c.daemonTake(c.first, source.Key, open.Key)
	held := c.await("the first team's take to reach the rig's hold", liveCustodyTakeOf(source.Key), 1)[0]
	c.revoke(source)
	revoked := c.custody(source.Key, open.Key)
	if revoked.Readiness <= held.Readiness {
		t.Fatalf("readiness-unheld: the revoked pass left %s at readiness %d, want a readiness after %d", source.Key, revoked.Readiness, held.Readiness)
	}
	c.gate.disarm()
	stale := c.await("Dispatch's answer to the held take", func(x liveCustodyExchange) bool {
		return x.Seq == held.Seq && x.Done
	}, 1)[0]
	if !stale.Received {
		t.Fatalf("readiness-unheld: the held take %s got no answer from Dispatch (%s %s)", stale.RequestID, stale.Fate, stale.Failure)
	}
	answer := testwait.Receive(t, "the first team's daemon's answer to its stale take", first)
	t.Logf("Dispatch answered the take %s at readiness %d with HTTP %d %s; the first team's daemon answered HTTP %d %s (%v)",
		stale.RequestID, stale.Readiness, stale.Status, stale.Answer, answer.status, answer.body, answer.err)
	c.settle("readiness-unheld: before readiness returned", source.Key)
	var staleGrant struct {
		Attempt string `json:"attempt"`
	}
	_ = json.Unmarshal([]byte(stale.Answer), &staleGrant)
	if staleGrant.Attempt != "" || answer.taken.Attempt != "" {
		t.Errorf("readiness-unheld: the stale take %s got the grant %q from Dispatch and %q from the daemon, want a refusal from both",
			stale.RequestID, staleGrant.Attempt, answer.taken.Attempt)
	}
	settled := c.custody(source.Key, open.Key)
	if take, ok := settled.takeOf(held.RequestID); ok || settled.Attempt != "" || len(settled.Attempts) != 0 {
		t.Fatalf("readiness-unheld: Dispatch granted the stale take of %s (record %+v) or holds it as %+v, want an empty slot before readiness returns",
			source.Key, take, settled)
	}
	if started := c.sourceExecs(source.Key); len(started) != 0 {
		t.Errorf("readiness-unheld: the stale take of %s started %d task processes before readiness returned (%s)", source.Key, len(started), liveCustodyTrace(started))
	}
	c.requireUnreleased("readiness-unheld: before readiness returned", source.Key, open.Key, settled)
	c.home.approve(source.PrimaryArtifactID)
	restored := c.readinessReturned(source.Key, open.Key, revoked.Readiness)
	taken := testwait.Receive(t, "the other team's daemon's answer to its take", c.daemonTake(c.second, source.Key, open.Key))
	t.Logf("the other team's daemon answered its take after readiness returned with HTTP %d %s (%v)", taken.status, taken.body, taken.err)
	takes := c.gate.seen(func(x liveCustodyExchange) bool {
		return liveCustodyTakeOf(source.Key)(x) && x.TeamRun == c.second.run && x.Done
	})
	after := c.custody(source.Key, open.Key)
	var granted []liveCustodyTakeRecord
	for _, x := range takes {
		if take, ok := after.takeOf(x.RequestID); ok && take.TeamRun == c.second.run && take.Readiness >= restored {
			granted = append(granted, take)
		}
	}
	if len(granted) != 1 || after.Attempt != granted[0].Attempt {
		t.Errorf("readiness-unheld: the other team's take of %s after readiness returned committed %d grants (%+v) over its requests %+v, want its one grant; custody %+v",
			source.Key, len(granted), granted, takes, after)
	}
	c.requireOneStart("readiness-unheld: after readiness returned to the other team", c.second, c.first, source.Key, after.Attempt, restored)
	c.requireUnreleased("readiness-unheld: after readiness returned to the other team", source.Key, open.Key, c.custody(source.Key, open.Key), c.second)
}

func (c *liveCustodyRig) readinessReturned(issue, task string, revoked int64) int64 {
	c.t.Helper()
	var slot dispatch.WorkflowTaskSlot
	returned := func() bool {
		var snapshot struct {
			Tasks []dispatch.WorkflowTaskSlot `json:"tasks"`
		}
		if err := json.Unmarshal(c.call("readiness-returned", http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK), &snapshot); err != nil {
			c.t.Fatal(err)
		}
		for _, s := range snapshot.Tasks {
			if s.Key == task {
				slot = s
			}
		}
		return slot.ReadinessRevision > revoked && (slot.Attempt == "" && slot.Ready || slot.Attempt != "" && slot.LaunchReady)
	}
	if !testwait.Holds(liveCustodyStartBound, testwait.Poll, returned) {
		c.t.Fatalf("the required pass of %s did not return after revision %d: slot %+v", issue, revoked, slot)
	}
	return slot.ReadinessRevision
}
