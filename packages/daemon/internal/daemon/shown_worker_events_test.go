package daemon

import (
	"context"
	"maps"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheStateLaneKeepsTheWorkersOfTwoTaskAgentsThatTheStateShows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		launched     bool
		entered      []taskAgent
		shown, other taskAgent
	}{
		{"one role with no phase entry shows the first token", true, nil, taskImplementer, taskImplementer2},
		{"one role shows the agent of its newest phase entry", true, []taskAgent{taskImplementer, taskImplementer2}, taskImplementer2, taskImplementer},
		{"one role of two claims that no task launch holds shows the first token", false, nil, taskImplementer, taskImplementer2},
		{"two roles each show their own agent", true, []taskAgent{taskImplementer, taskTester}, taskImplementer, taskTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newShownWorkerRig(t, tc.shown, tc.other)
			r.publish(t)
			if tc.launched {
				r.launchTasks(t, tc.shown, tc.other)
			}
			for i, agent := range tc.entered {
				r.write(t, "the phase entry of "+string(agent.name), r.enter(agent, int64(i+1)))
			}
			visible := []taskAgent{tc.shown}
			if tc.other.role != tc.shown.role {
				visible = append(visible, tc.other)
			}
			r.step(t, "the other agent's admission", r.put(tc.other, supervise.StateQueued), tc.other)
			r.step(t, "the other agent's turn before the shown agent's admission", r.put(tc.other, supervise.StateWorking), tc.other)
			r.step(t, "the shown agent's admission", r.put(tc.shown, supervise.StateQueued), visible...)
			for _, step := range []struct {
				name  string
				agent taskAgent
				state supervise.ClaimState
			}{
				{"the other agent's ready while the shown agent is queued", tc.other, supervise.StateReady},
				{"the shown agent's turn", tc.shown, supervise.StateWorking},
				{"the other agent's failure while the shown agent works", tc.other, supervise.StateFailed},
				{"the shown agent's ready after the other agent's failure", tc.shown, supervise.StateReady},
				{"the other agent's queue for a relaunch", tc.other, supervise.StateQueued},
				{"the other agent's relaunch", tc.other, supervise.StateLaunching},
				{"the other agent's turn while the shown agent is ready", tc.other, supervise.StateWorking},
				{"the shown agent's failure while the other agent works", tc.shown, supervise.StateFailed},
				{"the other agent's ready after the shown agent's failure", tc.other, supervise.StateReady},
				{"the other agent's end before the shown agent's", tc.other, supervise.StateQueued},
				{"the shown agent's turn after the other agent's end", tc.shown, supervise.StateWorking},
				{"the shown agent's end after the other agent's", tc.shown, supervise.StateQueued},
				{"the other agent's turn after the shown agent's end", tc.other, supervise.StateWorking},
				{"the other agent's end after the shown agent's", tc.other, supervise.StateQueued},
			} {
				r.step(t, step.name, r.put(step.agent, step.state), visible...)
			}
		})
	}
}

func TestTheStateLaneTellsAShownWorkerThatChangesWithNoClaimWrite(t *testing.T) {
	t.Parallel()
	published := func(t *testing.T) *shownWorkerRig {
		t.Helper()
		r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
		r.publish(t)
		r.launchTasks(t, taskImplementer, taskImplementer2)
		return r
	}

	t.Run("a phase entry replaces the shown worker", func(t *testing.T) {
		r := published(t)
		r.step(t, "implementer-2's ready", r.put(taskImplementer2, supervise.StateReady), taskImplementer2)
		r.step(t, "implementer's turn", r.put(taskImplementer, supervise.StateWorking), taskImplementer)
		r.step(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1), taskImplementer2)
		r.step(t, "implementer's last update, written again once it is hidden", r.put(taskImplementer, supervise.StateWorking), taskImplementer2)
		r.step(t, "implementer's delayed failure once it is hidden", r.put(taskImplementer, supervise.StateFailed), taskImplementer2)
		r.step(t, "implementer's newer phase entry", r.enter(taskImplementer, 2), taskImplementer)
		r.step(t, "implementer-2's turn and newer phase entry in one transaction",
			r.together(r.put(taskImplementer2, supervise.StateWorking), r.enter(taskImplementer2, 3)), taskImplementer2)
	})

	t.Run("a run and its phase row written apart each choose the shown worker", func(t *testing.T) {
		r := published(t)
		r.step(t, "implementer's ready", r.put(taskImplementer, supervise.StateReady), taskImplementer)
		r.step(t, "implementer-2's turn", r.put(taskImplementer2, supervise.StateWorking), taskImplementer)
		r.step(t, "implementer-2's run with no phase row", r.startRun(taskImplementer2, 1), taskImplementer)
		r.step(t, "the phase row of implementer-2's run", r.putPhaseRow(taskImplementer2), taskImplementer2)
		r.step(t, "implementer's newer phase entry", r.enter(taskImplementer, 2), taskImplementer)
		r.step(t, "implementer-2's newest run over its stored phase row", r.startRun(taskImplementer2, 3), taskImplementer2)
	})

	t.Run("a rolled-back update tells nothing and keeps the next one's change", func(t *testing.T) {
		r := published(t)
		r.step(t, "implementer-2's turn", r.put(taskImplementer2, supervise.StateWorking), taskImplementer2)
		r.step(t, "implementer's ready", r.put(taskImplementer, supervise.StateReady), taskImplementer)
		r.step(t, "implementer's rolled-back failure", r.rolledBack(r.put(taskImplementer, supervise.StateFailed)), taskImplementer)
		r.step(t, "implementer-2's rolled-back phase entry", r.rolledBack(r.enter(taskImplementer2, 1)), taskImplementer)
		r.step(t, "implementer's failure", r.put(taskImplementer, supervise.StateFailed), taskImplementer)
		r.step(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1), taskImplementer2)
	})

	queuedAgentShown := func(t *testing.T, hidden supervise.ClaimState) *shownWorkerRig {
		t.Helper()
		r := published(t)
		r.step(t, "implementer-2's queue", r.put(taskImplementer2, supervise.StateQueued), taskImplementer2)
		r.step(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1), taskImplementer2)
		r.step(t, "implementer's update while it is hidden", r.put(taskImplementer, hidden), taskImplementer2)
		return r
	}

	t.Run("the issue's end with no linger shows the running agent in the same write", func(t *testing.T) {
		r := queuedAgentShown(t, supervise.StateWorking)
		r.step(t, "the issue's end with no linger", r.move(phase.Done, "done", lingerEnd(0)), taskImplementer)
		r.step(t, "implementer-2's delayed queue after the issue's end", r.put(taskImplementer2, supervise.StateQueued), taskImplementer)
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer2)
	})

	t.Run("the write that ends the issue's linger shows the running agent", func(t *testing.T) {
		r := queuedAgentShown(t, supervise.StateWorking)
		r.step(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)), taskImplementer2)
		r.step(t, "the write that ends the linger", r.move(phase.Done, "done", nil), taskImplementer)
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer2)
	})

	t.Run("the passing of the issue's linger shows the running agent", func(t *testing.T) {
		r := queuedAgentShown(t, supervise.StateWorking)
		r.step(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)), taskImplementer2)
		r.step(t, "the passing of the linger", r.letTheLingerPass(), taskImplementer)
		r.step(t, "implementer-2's delayed queue after the linger", r.put(taskImplementer2, supervise.StateQueued), taskImplementer)
		r.step(t, "implementer's ready after the linger", r.put(taskImplementer, supervise.StateReady), taskImplementer)
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer2)
	})

	t.Run("the passing of the issue's linger removes the last worker of the role", func(t *testing.T) {
		r := queuedAgentShown(t, supervise.StateQueued)
		r.step(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)), taskImplementer2)
		r.step(t, "the passing of the linger", r.letTheLingerPass())
		r.step(t, "implementer-2's delayed queue after the linger", r.put(taskImplementer2, supervise.StateQueued))
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer2)
	})

	t.Run("the issue's end removes the last worker of the role", func(t *testing.T) {
		r := published(t)
		r.step(t, "implementer's queue", r.put(taskImplementer, supervise.StateQueued), taskImplementer)
		r.step(t, "implementer-2's queue", r.put(taskImplementer2, supervise.StateQueued), taskImplementer)
		r.step(t, "the issue's end", r.move(phase.Done, "done", nil))
		r.step(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer)
	})
}

func TestTheRunningOutboxTellsTheShownWorkerWhenTheIssuesLingerEnds(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
	r.clock.advance(time.Minute)
	runner := r.workflow.newOutbox(r.publisher, nil, nil, nil, false)
	runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneLifecycle || lane == record.LaneState }
	r.workflow.outboxWake.Store(runner)
	r.publish(t)
	r.launchTasks(t, taskImplementer, taskImplementer2)
	runLanes(t, runner, r.clock)

	lingerUntil := r.clock.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	untilLingerEnds := lingerUntil.Sub(r.clock.Now())
	r.write(t, "implementer-2's queue", r.put(taskImplementer2, supervise.StateQueued))
	r.write(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1))
	r.write(t, "implementer's turn while it is hidden", r.put(taskImplementer, supervise.StateWorking))
	r.write(t, "the issue's end with a linger", r.move(phase.Done, "done", &lingerUntil))
	r.awaitAgreement(t, "the issue's end with a linger", taskImplementer2)
	testwait.Eventually(t, "the outbox to wait for the refresh due at the linger's end", func() bool {
		live, _ := r.clock.armed(untilLingerEnds)
		return live == 1
	})

	r.clock.advance(untilLingerEnds - time.Microsecond)
	testwait.Eventually(t, "the outbox to look a microsecond before the linger's end and wait again", func() bool {
		r.clock.fire(untilLingerEnds)
		live, _ := r.clock.armed(time.Microsecond)
		return live == 1
	})
	if rows := r.refreshRows(t).queued; rows != 1 {
		t.Fatalf("%d refresh rows are queued a microsecond before the linger's end, want the 1 that is due at its end", rows)
	}
	r.awaitAgreement(t, "the last microsecond of the linger", taskImplementer2)

	r.clock.advance(time.Microsecond)
	testwait.Eventually(t, "the outbox to run and finish the refresh due at the linger's end", func() bool {
		r.clock.fire(time.Microsecond)
		return r.refreshRows(t).queued == 0
	})
	r.awaitAgreement(t, "the linger's end", taskImplementer)
}

func TestTheStateLaneStartedOverStoredClaimsKeepsTheWorkersThatTheStateShows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                          string
		implementer, otherImplementer supervise.ClaimState
		first                         func(*shownWorkerRig) workerUpdate
		shown                         []taskAgent
	}{
		{"the first update is the hidden agent's", supervise.StateWorking, supervise.StateReady,
			func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer2, supervise.StateFailed) }, []taskAgent{taskImplementer}},
		{"the first update is the hidden agent's phase entry", supervise.StateWorking, supervise.StateReady,
			func(r *shownWorkerRig) workerUpdate { return r.enter(taskImplementer2, 1) }, []taskAgent{taskImplementer2}},
		{"the first update is the issue's end", supervise.StateQueued, supervise.StateQueued,
			func(r *shownWorkerRig) workerUpdate { return r.move(phase.Done, "done", nil) }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
			r.launchTasks(t, taskImplementer, taskImplementer2)
			r.write(t, "implementer's stored state", r.put(taskImplementer, tc.implementer))
			r.write(t, "implementer-2's stored state", r.put(taskImplementer2, tc.otherImplementer))
			r.publish(t)
			r.startFromTheObservedState(t)
			r.write(t, tc.name, tc.first(r))
			r.follow(t, tc.name)
			r.agree(t, tc.name, tc.shown...)
		})
	}
}

func TestTheStateLaneKeepsTheShownWorkerWhenUpdatesOverlap(t *testing.T) {
	t.Parallel()
	for _, overlap := range []struct {
		name string
		run  func(*shownWorkerRig, *testing.T, workerUpdate, workerUpdate)
	}{
		{"the first is uncommitted", (*shownWorkerRig).secondWhileFirstIsUncommitted},
		{"the first is in its commit", (*shownWorkerRig).secondWhileFirstIsInItsCommit},
	} {
		for _, pair := range []struct {
			name          string
			implementer   supervise.ClaimState
			first, second func(*shownWorkerRig) workerUpdate
			shown         taskAgent
		}{
			{"the hidden agent's failure, then the shown agent's turn", supervise.StateReady,
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer2, supervise.StateFailed) },
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer, supervise.StateWorking) }, taskImplementer},
			{"the shown agent's turn, then the phase entry that hides it", supervise.StateReady,
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer, supervise.StateWorking) },
				func(r *shownWorkerRig) workerUpdate { return r.enter(taskImplementer2, 1) }, taskImplementer2},
			{"a phase entry, then the turn of the agent it hides", supervise.StateReady,
				func(r *shownWorkerRig) workerUpdate { return r.enter(taskImplementer2, 1) },
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer, supervise.StateWorking) }, taskImplementer2},
			{"the issue's end, then the turn of the agent it uncovers", supervise.StateQueued,
				func(r *shownWorkerRig) workerUpdate { return r.move(phase.Done, "done", nil) },
				func(r *shownWorkerRig) workerUpdate { return r.put(taskImplementer2, supervise.StateWorking) }, taskImplementer2},
		} {
			t.Run(pair.name+", while "+overlap.name, func(t *testing.T) {
				r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
				r.publish(t)
				r.launchTasks(t, taskImplementer, taskImplementer2)
				r.write(t, "implementer's stored state", r.put(taskImplementer, pair.implementer))
				r.write(t, "implementer-2's stored state", r.put(taskImplementer2, supervise.StateReady))
				r.startFromTheObservedState(t)
				overlap.run(r, t, pair.first(r), pair.second(r))
				r.follow(t, pair.name)
				r.agree(t, pair.name, pair.shown)
			})
		}
	}
}

func TestAStateReadBetweenALingersEndAndItsTimerFollowsTheStateLane(t *testing.T) {
	t.Parallel()
	readLate := func(t *testing.T) *shownWorkerRig {
		t.Helper()
		r := newLingeringWorkerRig(t)
		r.clock.advance(2 * time.Hour)
		r.startFromTheObservedState(t)
		return r
	}

	t.Run("the issue returns before the timer", func(t *testing.T) {
		r := readLate(t)
		r.tells(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer)
		r.tellsNothing(t, "the overdue timer", r.refresh())
		r.agree(t, "the overdue timer", taskImplementer)
	})

	t.Run("the timer alone removes the worker", func(t *testing.T) {
		r := readLate(t)
		r.tells(t, "the timer", r.refresh())
		r.tellsNothing(t, "the timer, run again", r.refresh())
		r.tells(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer)
	})

	t.Run("a clock that goes back shows no worker again", func(t *testing.T) {
		r := readLate(t)
		r.tells(t, "the timer", r.refresh())
		r.clock.advance(-90 * time.Minute)
		r.tellsNothing(t, "the timer on the earlier clock", r.refresh())
		r.agree(t, "the timer on the earlier clock")
		r.tells(t, "the issue's return on the earlier clock", r.move(phase.Implementing, "in_progress", nil), taskImplementer)
	})
}

func TestALingersTimerRunBeforeItsDeadlineWaitsForIt(t *testing.T) {
	t.Parallel()
	r := newLingeringWorkerRig(t)
	r.clock.advance(2 * time.Hour)
	r.startFromTheObservedState(t)
	runner := r.workflow.newOutbox(r.publisher, nil, nil, nil, false)
	runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneLifecycle }
	runner.clock = r.clock
	var stepBack sync.Once
	runner.now = func() time.Time {
		if r.refreshRows(t).leased == 1 {
			stepBack.Do(func() { r.clock.advance(-90 * time.Minute) })
		}
		return r.clock.Now()
	}

	r.tellsNothing(t, "the timer on a clock that went back after its claim", runner.RunOnce)
	if rows := r.refreshRows(t); rows.queued != 1 || rows.waiting != 1 {
		t.Fatalf("after a run before the linger's end %d refresh rows are queued and %d wait for that end after one attempt, want 1 and 1", rows.queued, rows.waiting)
	}
	r.agree(t, "the timer on a clock that went back after its claim", taskImplementer)

	r.clock.advance(2 * time.Hour)
	r.tells(t, "the timer past the linger's end", runner.RunOnce)
	if queued := r.refreshRows(t).queued; queued != 0 {
		t.Errorf("%d refresh rows are queued after the run past the linger's end, want none", queued)
	}
}

func TestAWriteOfOneIssueTellsTheWorkersOfEveryLingerThatEnded(t *testing.T) {
	t.Parallel()
	const neighbor = "LEGION-405"
	neighborTester := taskAgent{"a", "tester", claim.RoleTester, "legion-legion-legion-405-tester"}
	r := newLingeringWorkerRig(t)
	r.issue = neighbor
	r.write(t, "the neighbor's end with a later linger", r.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		issue := observedIssue(neighbor, neighbor, "", "done", phase.Done)
		issue.LingerUntil = lingerEnd(90 * time.Minute)
		_, err := recordtest.SeedAt(ctx, tx, records, issue, phase.Done)
		return err
	}))
	r.write(t, "the neighbor tester's queue", r.put(neighborTester, supervise.StateQueued))
	r.startFromTheObservedState(t)
	r.agree(t, "both lingers' start", neighborTester)
	r.clock.advance(2 * time.Hour)
	r.tells(t, "the first issue's return", r.move(phase.Implementing, "in_progress", nil))
	r.tellsNothing(t, "the neighbor's overdue timer", r.refresh())
}

func TestARestartTellsTheWorkerWhoseLingerEndedWhileTheDaemonWasDown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(*shownWorkerRig, *testing.T)
	}{
		{"the last publication is recorded", func(*shownWorkerRig, *testing.T) {}},
		{"no publication is recorded", (*shownWorkerRig).forgetThePublishedClaims},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLingeringWorkerRig(t)
			r.startFromTheObservedState(t)
			r.agree(t, "the last read before the stop", taskImplementer)
			tc.stop(r, t)
			r.clock.advance(2 * time.Hour)
			r.restart(t)
			r.follow(t, "the restart")
			r.agree(t, "the restart")
			r.tellsNothing(t, "the overdue timer", r.refresh())
			r.tells(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer)
		})
	}
}

func TestARestartWithNoPublicationClearsAReusedAgentsRetainedRole(t *testing.T) {
	t.Parallel()
	reusedAsReviewer := taskAgent{taskImplementer.task, taskImplementer.name, claim.RoleReviewer, taskImplementer.token}
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	r.launchTasks(t, taskImplementer)
	r.write(t, "implementer's phase entry", r.enter(taskImplementer, 1))
	r.write(t, "the reused agent's queue as reviewer", r.put(reusedAsReviewer, supervise.StateQueued))
	r.write(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)))
	r.startFromTheObservedState(t)
	r.agree(t, "the last read before the stop", taskImplementer, reusedAsReviewer)
	r.forgetThePublishedClaims(t)
	r.clock.advance(2 * time.Hour)
	r.restart(t)
	r.follow(t, "the restart")
	r.agree(t, "the restart")
	r.tellsNothing(t, "the overdue timer", r.refresh())
	r.tells(t, "the issue's return", r.move(phase.Implementing, "in_progress", nil), taskImplementer, reusedAsReviewer)
}

func TestARestartWithNoPublicationClearsOnlyAbsentHiddenRolesWhenAnotherClaimStaysShown(t *testing.T) {
	t.Parallel()
	reusedAsImplementer := taskAgent{taskTester.task, taskTester.name, claim.RoleImplementer, taskTester.token}
	r := newShownWorkerRig(t, taskImplementer, taskTester)
	r.publish(t)
	r.launchTasks(t, taskImplementer, taskTester)
	r.write(t, "tester's phase entry", r.enter(taskTester, 1))
	r.write(t, "implementer's phase entry", r.enter(taskImplementer, 2))
	r.write(t, "implementer's ready", r.put(taskImplementer, supervise.StateReady))
	r.write(t, "the reused tester's queue as implementer", r.put(reusedAsImplementer, supervise.StateQueued))
	r.write(t, "the issue's end with a linger", r.move(phase.Done, "done", lingerEnd(time.Hour)))
	r.startFromTheObservedState(t)
	r.agree(t, "the last read before the stop", taskImplementer, taskTester)
	r.forgetThePublishedClaims(t)
	r.clock.advance(2 * time.Hour)
	r.restart(t)
	moves := r.receive(t)
	got := map[workerField][2]string{}
	for _, move := range moves {
		got[move.field] = [2]string{move.old, move.next}
	}
	want := map[workerField][2]string{
		{stateevent.FieldClaim, claim.RoleImplementer}:  {"null", `"running"`},
		{stateevent.FieldInTurn, claim.RoleImplementer}: {"null", "false"},
		{stateevent.FieldClaim, claim.RoleTester}:       {`"queued"`, "null"},
		{stateevent.FieldInTurn, claim.RoleTester}:      {"false", "null"},
	}
	if !maps.Equal(got, want) {
		t.Errorf("the restart told %v, want %v", got, want)
	}
	r.agree(t, "the restart", taskImplementer)
	freshReader := map[workerField]string{}
	for _, move := range moves {
		if move.next == "null" {
			delete(freshReader, move.field)
		} else {
			freshReader[move.field] = move.next
		}
	}
	if observed := r.observed(t); !maps.Equal(freshReader, observed) {
		t.Errorf("a reader starting empty holds %v after the restart, want %v", freshReader, observed)
	}
}

func TestARestartWithNoPublicationLeavesAForeignIssuesRetainedRolesUnread(t *testing.T) {
	t.Parallel()
	foreignReusedAsReviewer := taskAgent{peerIssueImplementer.task, peerIssueImplementer.name, claim.RoleReviewer, peerIssueImplementer.token}
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	peer := startClaimPeer(t, r)
	r.issue = peerClaimIssue
	r.write(t, "the peer's issue", putPeerIssue(peer, phase.Implementing, "in_progress"))
	r.write(t, "the peer's retained implementer run", enterPeerIssue(peer, peerIssueImplementer))
	r.write(t, "the foreign claim reused as reviewer", r.put(foreignReusedAsReviewer, supervise.StateQueued))
	r.startFromTheObservedState(t)
	r.agree(t, "the last read before the stop", foreignReusedAsReviewer)
	if _, err := r.pool.Exec(t.Context(), `update issues set phase = 'done', status = 'done' where key = $1`, r.issue); err != nil {
		t.Fatalf("end the foreign issue without publishing: %v", err)
	}
	for _, forget := range []string{
		`delete from selected_claim_states where project = 'LEGION'`,
		`update state_publication set claims_visible_at = null where project = 'LEGION'`,
	} {
		if _, err := r.pool.Exec(t.Context(), forget); err != nil {
			t.Fatalf("forget LEGION's published claims (%s): %v", forget, err)
		}
	}
	r.restart(t)
	r.follow(t, "the restart")
	r.agree(t, "the restart")
}

func TestAFirstPublicationCorrectsTheWorkerThatAReaderHolds(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	r.launchTasks(t, taskImplementer)
	r.write(t, "implementer's ready", r.put(taskImplementer, supervise.StateReady))
	r.startFromTheObservedState(t)
	r.forgetThePublishedClaims(t)
	if _, err := r.pool.Exec(t.Context(), `update claims set state = 'working' where token = $1`, string(taskImplementer.token)); err != nil {
		t.Fatalf("move the claim with no publication: %v", err)
	}
	r.restart(t)
	r.receive(t)
	r.agree(t, "the first publication", taskImplementer)
	r.restart(t)
	if moves := r.receive(t); len(moves) != 0 {
		t.Errorf("a second restart told %+v, want nothing", moves)
	}
}

func TestTheStateLaneTellsTheWorkersOfAnotherProjectsIssue(t *testing.T) {
	t.Parallel()
	foreignImplementer := taskAgent{"a", "implementer", claim.RoleImplementer, "legion-legion-other-12-implementer"}
	openOperatorTree := func(r *shownWorkerRig, tree string) workerUpdate {
		return func(ctx context.Context) error {
			_, err := r.claims.OpenOperatorTreeLifecycle(ctx, "legion", tree, func(context.Context, pgx.Tx) error { return nil })
			return err
		}
	}

	t.Run("a worker that the state shows", func(t *testing.T) {
		r := newShownWorkerRig(t, taskImplementer)
		r.issue = "OTHER-12"
		r.publish(t)
		r.write(t, "the operator's tree", openOperatorTree(r, r.issue))
		r.step(t, "the foreign implementer's queue", r.put(foreignImplementer, supervise.StateQueued), foreignImplementer)
		r.step(t, "the foreign implementer's turn", r.put(foreignImplementer, supervise.StateWorking), foreignImplementer)
		r.step(t, "the foreign implementer's failure", r.put(foreignImplementer, supervise.StateFailed), foreignImplementer)
	})

	t.Run("a stored worker that only its tree's return shows", func(t *testing.T) {
		const tree = "OTHER-11"
		r := newShownWorkerRig(t, taskImplementer)
		r.issue = "OTHER-12"
		if _, err := r.pool.Exec(t.Context(), `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, $1, 'OTHER', 'foreign', 'done', 1, 'done', '1', 0)`, r.issue); err != nil {
			t.Fatalf("store the other project's issue: %v", err)
		}
		r.write(t, "the foreign implementer's stored state", func(ctx context.Context) error {
			_, err := r.claims.PutClaim(ctx, supervise.Claim{Token: foreignImplementer.token, Project: "legion", Tree: tree, Issue: r.issue,
				Role: foreignImplementer.role, Generation: 1, Session: foreignImplementer.session(), State: supervise.StateQueued})
			return err
		})
		r.publish(t)
		r.startFromTheObservedState(t)
		r.agree(t, "the first publication")
		r.tells(t, "the operator's tree", openOperatorTree(r, tree), foreignImplementer)
	})
}

func TestTheStateLaneKeepsTheWorkerOfAnIssueThatReturnsWhileItsTimerRuns(t *testing.T) {
	t.Parallel()
	for _, overlap := range []struct {
		name string
		run  func(*shownWorkerRig, *testing.T, workerUpdate, workerUpdate)
	}{
		{"the return is uncommitted", (*shownWorkerRig).secondWhileFirstIsUncommitted},
		{"the return is in its commit", (*shownWorkerRig).secondWhileFirstIsInItsCommit},
	} {
		t.Run(overlap.name, func(t *testing.T) {
			r := newLingeringWorkerRig(t)
			r.clock.advance(2 * time.Hour)
			r.startFromTheObservedState(t)
			overlap.run(r, t, r.move(phase.Implementing, "in_progress", nil), r.refresh())
			r.follow(t, "the return and the timer")
			r.agree(t, "the return and the timer", taskImplementer)
		})
	}
}
