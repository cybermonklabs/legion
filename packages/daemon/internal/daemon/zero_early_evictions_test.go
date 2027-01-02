package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func TestEachHoldOfAConvertedWorkerNamesItInTheRoundsReadingAfterTheOldGrace(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	for _, hold := range []string{"running turn", "unknown state after restart", "unsent turn end", "between turns", "wait for checks", "wait for own job"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(role), readyWorker(claim.RoleTester))
			c := rig.claimOf(role)
			runs := newTaskwayRuns()
			registry := taskway.NewRegistry()
			runs.serve(taskway.NewAgents(), registry, rig.sup.post, rig.st, rig.clock.Now, quietLogger())
			if err := runs.Ordered(rig.ctx, c.Token, podUpdatePod, c.Generation, c.Session); err != nil {
				t.Fatal(err)
			}
			if hold == "unknown state after restart" {
				restarted := newTaskwayRuns()
				registry = taskway.NewRegistry()
				restarted.serve(taskway.NewAgents(), registry, rig.sup.post, rig.st, rig.clock.Now, quietLogger())
				if err := restoreAgentRuns(rig.ctx, rig.st, []supervise.Claim{c}, registry, restarted); err != nil {
					t.Fatal(err)
				}
				runs = restarted
			}
			ends := &taskEnds{}
			rig.s.plan.agentRuns, rig.s.plan.taskEnds = runs, ends
			host := agentChild(c.Generation, "")
			host.Agent.Session = c.Session
			host.Agent.EndsUnsent = hold == "unsent turn end"
			if hold != "unknown state after restart" {
				runs.AgentStateTold(c.Token, podUpdatePod, 1, host)
			}
			launch := store.SavedTaskLaunch{Claim: c.Token, Session: c.Session, ProcessGeneration: c.Generation}
			launch.TaskLaunch = taskLaunchOf(c)
			launch.TeamRun = "team"
			snapshot := dispatch.WorkflowSnapshot{Issue: c.Issue}
			var launches []store.SavedTaskLaunch
			if hold == "running turn" {
				rig.handle(role, supervise.StreamTurnStart{Claim: c.Token})
			}
			switch hold {
			case "between turns", "wait for checks", "wait for own job":
				launches = []store.SavedTaskLaunch{launch}
				snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: launch.Attempt, TaskKey: launch.Task, Current: true}}
				if hold == "between turns" {
					end := turnEnd(c.Generation, c.Session, "worked", 1)
					end.End.Launches = []shimwire.LauncherTaskLaunch{{TaskLaunch: launch.TaskLaunch}}
					if err := runs.TurnEnded(rig.ctx, c.Token, podUpdatePod, end); err != nil {
						t.Fatal(err)
					}
				} else {
					wait := report.TaskWait{Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch, Session: c.Session,
						Current: true, WaitingOn: hold, OwnJob: new(hold == "wait for own job"), WakeAt: podUpdateStart.Add(7 * 24 * time.Hour)}
					snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: &wait}}}
				}
			}
			ends.read(snapshot, launches)
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(role, podUpdateRound)
			rig.clockAt(podUpdateStart.Add(72 * time.Hour))
			rig.sweepsSettled(1)
			claims, err := rig.s.supervisor.IssueClaims(rig.ctx, podUpdateIssue)
			if err != nil {
				t.Fatal(err)
			}
			group := rig.s.noticeGroup(claimsOf(claims, podUpdateIssue))
			held := rig.s.readRoundHolds(group, podUpdateRound, rig.s.roundClockNow())
			if name := roundClaimName(role, c.Token); !strings.Contains(held.refusal(), name) {
				t.Fatalf("after 72 hours, %s: the round's holds are %q, want them to name %s, whose own hold keeps the pod", hold, held.refusal(), name)
			}
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("after 72 hours, %s: the pod was replaced %d times, want never while its hold stands", hold, len(calls))
			}
		})
	}
}
