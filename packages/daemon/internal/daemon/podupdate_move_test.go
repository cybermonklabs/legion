package daemon

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	moveRoundOpens = "supervise: an update round opens over this issue's pod, whose agents run another way than acp_roles says"
	moveRoundHeld  = "supervise: this issue's agents do not move yet: its pod may hold work that origin does not have"
	moveRoundOver  = "supervise: no agent of this issue's pod runs another way than acp_roles says now; its update round ends with no replacement"
)

func (r *podUpdateRig) acpRoles(roles ...claim.Role) {
	r.s.plan.agentProgramOf = func(role claim.Role) string {
		if slices.Contains(roles, role) {
			return shimwire.AgentProgramOhMyPi
		}
		return ""
	}
	r.s.plan.agentRuns = newTaskwayRuns()
	r.s.plan.agentRuns.agents, r.s.plan.agentRuns.runs = taskway.NewAgents(), taskway.NewRegistry()
	r.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
}

func (r *podUpdateRig) launcherRan(role claim.Role) {
	c := r.claimOf(role)
	r.s.plan.agentRuns.runs.Ordered(c.Token, taskway.Run{Generation: c.Generation, PodUID: podOf(c.Locator)})
}

func (r *podUpdateRig) launcherToldIdle(role claim.Role) {
	c := r.claimOf(role)
	r.s.plan.agentRuns.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation})
}

func (r *podUpdateRig) sweepsHeld(what string, n int) {
	r.t.Helper()
	for range n {
		r.clock.advance(5 * time.Minute)
		r.sweepSettled()
		if replaced := r.replacements(); len(replaced) != 0 {
			r.t.Fatalf("%s: the pod was replaced %d times, want it kept", what, len(replaced))
		}
	}
}

func (r *podUpdateRig) wantMoveLogged(roles string) {
	r.t.Helper()
	opened := loggedMessages(r.t, r.logs.String(), moveRoundOpens)
	if len(opened) != 1 || opened[0]["issue"] != podUpdateIssue || opened[0]["round"] != podUpdateRound || opened[0]["roles"] != roles {
		r.t.Errorf("the lines of the round's opening are %+v, want one that names %s, %s and %s", opened, podUpdateIssue, podUpdateRound, roles)
	}
	var ends []map[string]any
	for _, line := range loggedLines(r.t, r.logs.String(), `"roles":"`+roles+`"`) {
		if line["msg"] != moveRoundOpens {
			ends = append(ends, line)
		}
	}
	if len(ends) != 1 || ends[0]["issue"] != podUpdateIssue || ends[0]["round"] != podUpdateRound {
		r.t.Errorf("the lines of the round's end are %+v, want one that names %s, %s and %s", ends, podUpdateIssue, podUpdateRound, roles)
	}
}

func TestAnAgentTakesTheWayOfTheSettingOnceItsTurnEnds(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.acpRoles(worker)
	rig.envoyTurn(worker)
	before := rig.claimOf(worker)

	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.sweepsHeld("while the implementer is in its turn", 4)
	if c := rig.claimOf(worker); c.State != supervise.StateWorking || c.Generation != before.Generation || c.Session != before.Session {
		t.Fatalf("the implementer in its turn went from %+v to %+v", before, c)
	}

	rig.handle(worker, supervise.StreamTurnEnd{Claim: rig.tokens[worker]})
	rig.awaitReplacement(1, "once the implementer's turn had ended")
	rig.awaitSwept(worker, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.displacedInto(worker, podUpdateReplacementPod)
	rig.launcherRan(worker)
	rig.sweepsSettled(3)
	if c := rig.claimOf(worker); c.UpdateRound != "" || c.Generation != before.Generation+1 || c.Session != before.Session {
		t.Errorf("the implementer that moved is at %+v, want generation %d of session %s and no round", c, before.Generation+1, before.Session)
	}
	if asks := rig.asks(); len(asks) != 0 {
		t.Errorf("the agents were asked %+v, want nothing: origin holds the workspace", asks)
	}
	rig.awaitReplacement(1, "in all")
	rig.wantMoveLogged(string(worker))
}

func TestAnAgentBetweenTurnsMovesWithItsOpenTaskAndItsConversation(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig, task := aWorkerWithItsLaunchedTask(t)
	first, before := rig.latest(), rig.claimOf(worker)
	rig.handle(worker, supervise.StreamTurnStart{Claim: first.Claim, DeliveryID: first.BindingID})
	rig.awaitClaim(worker, "the turn to take the task", func(c supervise.Claim) bool {
		return c.Pending != nil && !c.Pending.ConfirmedAt.IsZero()
	})
	rig.handle(worker, supervise.StreamTurnEnd{Claim: first.Claim})
	rig.handle(worker, supervise.StreamPromptResult{Claim: first.Claim, DeliveryID: first.BindingID, AgentInvoked: true, Status: "completed"})
	rig.awaitClaim(worker, "the turn's end to leave the launch's task owed", func(c supervise.Claim) bool {
		return c.State != supervise.StateWorking && c.Pending != nil && c.Pending.ID == first.BindingID
	})
	rig.reportsNothingRunning(worker)

	rig.acpRoles(worker)
	rig.roundEndsWithItsPod(worker)
	rig.displacedFor(worker, podUpdateReplacementPod)
	rig.startsItsTaskOnceMore(worker, task, first)

	resumed := rig.rt.CallsOf("Resume")
	if len(resumed) != 1 || resumed[0].Spec.ResumeSessionFile != before.SessionFile || rig.claimOf(worker).Session != before.Session {
		t.Errorf("the implementer moved by %+v, want one start in its conversation %s", resumed, before.SessionFile)
	}
}

func TestAPodWithWorkOriginLacksDoesNotMoveAndItsAgentsAreAskedOnce(t *testing.T) {
	t.Parallel()
	unread := errors.New("the launcher cannot read the workspace")
	for _, tc := range []struct {
		name   string
		holds  func(*podUpdateRig)
		frees  func(*podUpdateRig)
		reason string
	}{
		{name: "commits not pushed", reason: "origin lacks 2 commits",
			holds: func(r *podUpdateRig) {
				r.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Count: 2, Commits: []string{"a1b2c3d", "b2c3d4e"}})
			},
			frees: func(r *podUpdateRig) { r.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{}) }},
		{name: "a read that fails", reason: unread.Error(),
			holds: func(r *podUpdateRig) { r.rt.FailWorkspaceWork(podUpdateIssue, unread) },
			frees: func(r *podUpdateRig) { r.rt.FailWorkspaceWork(podUpdateIssue, nil) }},
		{name: "a read of another pod", reason: "the workspace read answered for pod",
			holds: func(r *podUpdateRig) { r.rt.ScriptIssuePod(podUpdateIssue, podUpdatePreviousPod) },
			frees: func(r *podUpdateRig) { r.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const worker = claim.RoleImplementer
			rig := newPodUpdateRig(t, readyWorker(worker))
			rig.acpRoles(worker)
			tc.holds(rig)

			rig.tick()
			rig.awaitRound(worker, podUpdateRound)
			rig.sweepsHeld("before the ask", 2)
			rig.runLane()
			rig.sweepsHeld("after the ask", 3)
			rig = rig.restart()
			rig.rt.ScriptPodDrift(rig.tokens[worker])
			rig.rt.ScriptIssuePodDrift(podUpdateIssue)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			tc.holds(rig)
			rig.sweepsHeld("after a restart of the daemon", 3)

			asks := rig.asks()
			if len(asks) != 1 || asks[0].Role != worker || asks[0].Round != podUpdateRound || !strings.Contains(asks[0].Text, "Push deliverable work") {
				t.Fatalf("the agents were asked %+v, want the implementer asked once to push", asks)
			}
			held := loggedMessages(t, rig.logs.String(), moveRoundHeld)
			if len(held) == 0 || held[0]["issue"] != podUpdateIssue || !strings.Contains(held[0]["reason"].(string), tc.reason) {
				t.Fatalf("the lines of the hold are %+v, want each to name %s and %q", held, podUpdateIssue, tc.reason)
			}
			wantField(t, held[0], "roles", worker)

			tc.frees(rig)
			rig.awaitReplacement(1, "once origin held the workspace")
		})
	}
}

func TestAnotherAgentsTurnKeepsThePodOfAnAgentThatMoves(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.acpRoles(claim.RoleImplementer)
	rig.envoyTurn(claim.RoleTester)

	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.sweepsHeld("while the tester of the same pod is in its turn", 3)

	rig.handle(claim.RoleTester, supervise.StreamTurnEnd{Claim: rig.tokens[claim.RoleTester]})
	rig.awaitReplacement(1, "once the tester's turn had ended")
	rig.wantMoveLogged(string(claim.RoleImplementer))
}

func TestBackgroundWorkKeepsThePodOfAnAgentThatMoves(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.acpRoles(worker)
	rig.reportsBackgroundWork(worker, "subagent")

	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.sweepsHeld("while a subagent of the implementer runs", 3)

	rig.reportsNothingRunning(worker)
	rig.awaitReplacement(1, "once the subagent had ended")
}

func TestAPauseKeepsThePodOfAnAgentThatMoves(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	paused := true
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: func() (int64, bool) { return 1, paused }}, readyWorker(worker))
	rig.acpRoles(worker)
	rig.sweepsHeld("while the project is paused", 3)
	rig.wantNoRound("while the project is paused")

	paused = false
	rig.awaitReplacement(1, "after the pause")
}

func TestAnAgentMovesBackWhenTheSettingNoLongerNamesItsRole(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.acpRoles()
	rig.launcherRan(worker)

	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.sweepsHeld("before its launcher has said whether a turn runs", 3)

	rig.launcherToldIdle(worker)
	rig.awaitReplacement(1, "once its launcher had said that no turn runs")
	rig.awaitSwept(worker, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.displacedInto(worker, podUpdateReplacementPod)
	rig.sweepsSettled(3)
	if c := rig.claimOf(worker); c.UpdateRound != "" {
		t.Errorf("the implementer that moved back records the round %q for %q", c.UpdateRound, c.UpdateReasons)
	}
	rig.awaitReplacement(1, "in all")
	rig.wantMoveLogged(string(worker))
}

func TestNoRoundOpensOverAgentsThatRunTheWayOfTheSetting(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*podUpdateRig){
		"no role is set": func(*podUpdateRig) {},
		"each agent runs as its role is set": func(r *podUpdateRig) {
			r.acpRoles(claim.RoleImplementer)
			r.launcherRan(claim.RoleImplementer)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			set(rig)
			rig.sweepsSettled(4)
			rig.wantNoRound(name)
			if reads := rig.rt.CallsOf("PodWorkspaceWork"); len(reads) != 0 {
				t.Errorf("the sweeps read the workspace %d times, want never", len(reads))
			}
		})
	}
}

func TestARestartOfTheDaemonNeitherLosesNorRepeatsAMove(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.acpRoles(worker)
	rig.envoyTurn(worker)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	before := rig.claimOf(worker)

	rig = rig.restart()
	rig.rt.ScriptPodDrift(rig.tokens[worker])
	rig.rt.ScriptIssuePodDrift(podUpdateIssue)
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
	rig.s.noteBootRounds(rig.sweptClaims())
	rig.sweepsHeld("while the implementer is in the turn it had at the restart", 3)
	rig.handle(worker, supervise.StreamTurnEnd{Claim: rig.tokens[worker]})
	rig.awaitReplacement(1, "by the daemon that restarted")
	rig.awaitSwept(worker, "its round to end with the pod", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.displacedInto(worker, podUpdateReplacementPod)
	rig.launcherRan(worker)

	rig = rig.restart()
	rig.rt.ScriptIssuePod(podUpdateIssue, podUpdateReplacementPod)
	rig.s.noteBootRounds(rig.sweptClaims())
	rig.sweepsSettled(3)
	if c := rig.claimOf(worker); c.Generation != before.Generation+1 || c.Session != before.Session || c.UpdateRound != "" {
		t.Errorf("the implementer went from %+v to %+v, want its session started once more and no round", before, c)
	}
	if replaced := rig.replacements(); len(replaced) != 0 {
		t.Errorf("the pod of the agent that moved was replaced %d times more", len(replaced))
	}
}

func TestARoundOfAMoveEndsWhenTheSettingIsWhatItsAgentsRun(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.acpRoles(worker)
	rig.envoyTurn(worker)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)

	rig.acpRoles()
	rig.tick()
	rig.awaitClaim(worker, "its round to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.handle(worker, supervise.StreamTurnEnd{Claim: rig.tokens[worker]})
	rig.sweepsHeld("after the setting was set back", 3)
	if over := loggedMessages(t, rig.logs.String(), moveRoundOver); len(over) != 1 || over[0]["roles"] != string(worker) {
		t.Errorf("the lines of the round's end are %+v, want one that names the implementer", over)
	}
}

type lacksProgramRuntime struct {
	*fake.Runtime
	pod string
}

func (r lacksProgramRuntime) PodLacksProgram(claim.Token, string) (string, bool) { return r.pod, true }

func TestAPodThatCannotRunTheNewWayIsReplacedOnlyForANewerImage(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(worker))
	rig.acpRoles(worker)
	rig.s.runtime = lacksProgramRuntime{Runtime: rig.rt, pod: podUpdatePod}
	rig.sweepsSettled(3)
	rig.wantNoRound("a pod of the configured image that lacks the program")

	rig.rt.ScriptPodDrift(rig.tokens[worker], runtime.DriftReason{Kind: runtime.DriftImage, Text: podUpdateTwoReasons})
	rig.awaitReplacement(1, "whose next pod has the program")
}
