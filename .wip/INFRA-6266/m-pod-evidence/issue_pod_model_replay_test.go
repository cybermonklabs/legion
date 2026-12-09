package daemon

//ci:reads tests/models/issue-pod/** TestIssuePodModelAgreesWithTheCode replays these protocol actions

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	evidence "github.com/sjawhar/legion/daemon/internal/podmodelevidence"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Historical evidence, not a permanent daemon test. All actual state is in an existing rig's
// store, machines, launcher, Kubernetes objects or runtime call log. There is no actual-side
// round/stop/hang/charge state machine. See interfaces.md for the unavailable baseline APIs.
func TestIssuePodModelAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps int
	}{
		{"round_background", 8}, {"named_end", 7}, {"legacy_end", 5}, {"dirty_round", 5},
		{"breaking_dirty", 5}, {"held_task", 6}, {"old_report", 8},
	} {
		t.Run(tc.name, func(t *testing.T) { replayPodRound(t, tc.name, tc.steps) })
	}
	for _, tc := range []struct {
		name  string
		steps int
	}{
		{"pause_subagent", 4}, {"pause_job", 4}, {"pause_no_report", 4},
		{"pause_late_report", 8}, {"pause_turn_bound", 8},
	} {
		t.Run(tc.name, func(t *testing.T) { replayPodPause(t, tc.name, tc.steps) })
	}
	for _, tc := range []struct {
		name  string
		steps int
	}{{"leave_work", 5}, {"look_bound", 5}, {"refresh_work", 2}, {"direct_stop", 1}} {
		t.Run(tc.name, func(t *testing.T) { replayPodStopRows(t, tc.name, tc.steps) })
	}
	for _, name := range []string{"idle_dirty", "idle_unread", "idle_clean"} {
		t.Run(name, func(t *testing.T) { replayPodIdle(t, name) })
	}
	t.Run("full_daemon_idle", replayPodFullDaemonIdle)
}

func replayPodRound(t *testing.T, name string, steps int) {
	var rig *podUpdateRig
	roles := []claim.Role{claim.RoleImplementer, claim.RoleTester}
	evidence.Replay(t, name, steps, func(state modelreplay.State, event string, want modelreplay.Record) error {
		if state.Index == 0 {
			rig = newPodUpdateRigWith(t, podUpdateRigOptions{}, readyWorker(roles[0]), readyWorker(roles[1]))
			for _, role := range roles {
				rig.reportsNothingRunning(role)
			}
		}
		before := rig.claimOf(roles[0]).UpdateRound
		switch event {
		case "init", "stutter":
		case "breaking-drift":
			rig.drifts(podUpdateDrift)
		case "waiting-drift":
			rig.driftsBy(runtime.DriftReason{Kind: runtime.DriftRoleOverlays, Text: "the pod keeps its old role overlays"})
		case "sweep", "legacy-round":
			if name == "dirty_round" && before == "" {
				// At this baseline the controller route is the existing way to open a
				// nonbreaking round. It reaches the same production disk-keep decision.
				newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
			} else {
				rig.tick()
			}
			rig.settleAll()
		case "ask-round":
			for _, role := range roles {
				rig.awaitAsked(role, podUpdateRound)
			}
		case "answer":
			rig.answersWithoutReport(roles[0], "head-a")
		case "peer-answer":
			rig.answersWithoutReport(roles[1], "head-b")
		case "running":
			rig.reportsBackgroundWork(roles[0], "subagent")
		case "settled":
			rig.reportsNothingRunning(roles[0])
		case "held-task":
			rig.handle(roles[0], supervise.RequestDeliver{Claim: rig.tokens[roles[0]], Task: "model held task", Generation: 1})
		case "pod-gone":
			rig.rt.FailPodDrift(runtime.ErrPodGone)
		case "turn":
			rig.handle(roles[0], supervise.StreamTurnStart{Claim: rig.tokens[roles[0]]})
		case "end-turn":
			rig.handle(roles[0], supervise.StreamTurnEnd{Claim: rig.tokens[roles[0]]})
		case "dirty-disk":
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, runtime.WorkspaceWork{Head: "head-a", Changed: true})
		case "unread-disk":
			rig.rt.FailWorkspaceWork(podUpdateIssue, fmt.Errorf("model workspace read refused"))
		case "short-grace":
			rig.s.cfg.PodUpdateGrace = 10 * time.Minute
		case "restart":
			rig = rig.restart()
		case "tick", "half-hour", "ten-minutes":
			rig.clockAt(podUpdateStart.Add(time.Duration(evidence.Number(t, want, "now")) * time.Second))
		default:
			return fmt.Errorf("interface gap: round rig has no mapping for %q", event)
		}
		round := evidence.Record(t, want, "round")
		wantedRound := evidence.Number(t, round, "id")
		if (event == "sweep" || event == "legacy-round") && before == "" && wantedRound != 0 {
			rig.awaitRound(roles[0], podUpdateRound)
			rig.awaitRound(roles[1], podUpdateRound)
		}
		rig.settleAll()
		got := rig.claimOf(roles[0])
		// Compare stored rounds, not only the machine view that may precede its write.
		stored, err := rig.sup.Claims(rig.ctx)
		if err != nil {
			return err
		}
		for _, c := range stored {
			if c.Token != rig.tokens[roles[0]] && c.Token != rig.tokens[roles[1]] {
				continue
			}
			present := c.UpdateRound != ""
			if present != (wantedRound != 0) {
				return evidence.Difference("stored open round", c.UpdateRound, wantedRound)
			}
		}
		if got.UpdateRound != "" && wantedRound == 0 {
			return evidence.Difference("machine open round", got.UpdateRound, wantedRound)
		}
		calls := len(rig.rt.CallsOf("ReplacePod")) + len(rig.rt.CallsOf("ReplaceIssuePod"))
		expected := evidence.Number(t, want, "replacements")
		if calls != expected {
			return evidence.Difference("runtime pod replacement calls", calls, expected)
		}
		for i, role := range roles {
			c := rig.claimOf(role)
			model := evidence.Role(t, want, i)
			if c.Session != "ses_"+string(role) {
				return evidence.Difference("kept session", c.Session, "ses_"+string(role))
			}
			if wantedRound != 0 && (c.UpdateSignalledAt != nil) != (model["answered"] == true) {
				return evidence.Difference("stored round answer", c.UpdateSignalledAt != nil, model["answered"])
			}
		}
		if wantedRound != 0 && (event == "sweep" || event == "ask-round") {
			clock := roundClock{now: rig.clock.Now(), grace: rig.s.cfg.PodUpdateGrace}
			actual := clock.roundBound(stored, podUpdateRound)
			end := podUpdateStart.Add(time.Duration(evidence.Number(t, round, "end")+evidence.Number(t, round, "pause")) * time.Second)
			if actual == nil || !actual.Equal(end) {
				return evidence.Difference("effective end read by production roundBound", actual, end)
			}
		}
		if evidence.Role(t, want, 0)["delivered"] == true {
			testwait.Eventually(t, "the round's held task to be sent", func() bool {
				c := rig.claimOf(roles[0])
				return c.Pending != nil && !c.Pending.DeliveredAt.IsZero()
			})
		}
		// These cases should produce no stalled-round controller notice. The asks are checked through
		// the production lane above; a queued row is not treated as a published ask.
		if notices := rig.notices(); len(notices) != 0 {
			return evidence.Difference("unexpected controller notices", len(notices), 0)
		}
		return nil
	})
}

func replayPodPause(t *testing.T, name string, steps int) {
	var rig *pauseDaemonRig
	var token claim.Token
	var origin time.Time
	evidence.Replay(t, name, steps, func(state modelreplay.State, event string, want modelreplay.Record) error {
		if state.Index == 0 {
			rig = newPauseDaemonRig(t, func(c *config.Config) {
				c.WorkerSilence = 24 * time.Hour
				c.Runtime.Kubernetes.IdleRelease.IdleMinutes = 1440
			})
			issue := rig.issue(1)
			c := rig.running(issue, claim.RoleArchitect, supervise.StateIdle)
			token = c.Token
			rig.seed(rig.root(issue, phase.Planning), c)
			rig.boot()
			origin = rig.clock.Now()
		}
		if at := origin.Add(time.Duration(evidence.Number(t, want, "now")) * time.Second); at.After(rig.clock.Now()) {
			rig.advance(at.Sub(rig.clock.Now()))
		}
		switch event {
		case "init", "stutter", "tick", "ten-minutes":
		case "running", "background-job", "settled":
			kind := "subagent"
			if event == "background-job" {
				kind = "async-job"
			}
			activity := claim.SessionActivity{At: rig.clock.Now()}
			if event != "settled" {
				activity.BackgroundWork = claim.BackgroundWork{Running: true, Kinds: []string{kind}}
			}
			known, err := rig.st.PutClaimActivity(rig.ctx, token, rig.claim(token).Generation, activity)
			if err != nil || !known {
				return fmt.Errorf("report current launch: known=%t: %v", known, err)
			}
		case "no-report": // The fixture has sent no activity report; there is no actual-side reset.
		case "turn":
			rig.handle(token, supervise.StreamTurnStart{Claim: token})
		case "end-turn":
			rig.handle(token, supervise.StreamTurnEnd{Claim: token})
		case "pause": // The next ask is the operator API that both opens the pause and queues its stops.
		case "ask-pause":
			rig.pauseProject()
		case "decide-stop":
			rig.advance(0)
			got := rig.rt.suspendedOf(token)
			expected := evidence.Number(t, want, "stopped")
			if expected > 0 {
				rig.awaitState(token, supervise.StateSuspended, "the model's pause stop has completed")
				got = rig.rt.suspendedOf(token)
			}
			if got != expected {
				return evidence.Difference("pause runtime stops", got, expected)
			}
			stop := evidence.Record(t, want, "stop")
			if stop["active"] == true {
				if n := rig.count(`select count(*) from project_pause_stops where claim=$1 and ended_at is null`, string(token)); n != 1 {
					return evidence.Difference("durable open pause stop", n, 1)
				}
			}
		default:
			return fmt.Errorf("interface gap: pause rig has no mapping for %q", event)
		}
		if got := rig.claim(token).Session; got != "ses-"+string(token) {
			return evidence.Difference("pause keeps session", got, "ses-"+string(token))
		}
		return nil
	})
}

func replayPodIdle(t *testing.T, name string) {
	var rig *idleRig
	steps := 2
	if name == "idle_clean" {
		steps = 1
	}
	evidence.Replay(t, name, steps, func(state modelreplay.State, event string, want modelreplay.Record) error {
		if state.Index == 0 {
			rig = newIdleRig(t)
		}
		switch event {
		case "init", "stutter":
		case "dirty-disk":
			rig.rt.ScriptWorkspaceWork(rig.issue.Key, runtime.WorkspaceWork{Head: "model-head", Changed: true})
		case "unread-disk":
			rig.rt.FailWorkspaceWork(rig.issue.Key, fmt.Errorf("model workspace read refused"))
		case "idle":
			rig.w.releaseIdlePods(context.Background())
			rig.drain(t)
			_, got := rig.rt.reads()
			expected := evidence.Number(t, want, "replacements")
			if got != expected {
				return evidence.Difference("idle Sandbox teardowns", got, expected)
			}
			c := rig.machine.Claim()
			if (c.State == supervise.StateSuspended) != (expected > 0) {
				return evidence.Difference("idle claim suspended", c.State, expected > 0)
			}
			if expected == 0 && rig.marked(t) {
				return fmt.Errorf("declined idle release retained a release mark")
			}
		default:
			return fmt.Errorf("interface gap: idle rig has no mapping for %q", event)
		}
		return nil
	})
}

func replayPodFullDaemonIdle(t *testing.T) {
	var rig *idleWakeRig
	evidence.Replay(t, "full_daemon_idle", 4, func(state modelreplay.State, event string, want modelreplay.Record) error {
		if state.Index == 0 {
			rig = newIdleWakeRig(t, nil, idleRigSubagent)
			rig.awaitStartTask(rig.issue(idleRigSubagent))
		}
		issue := rig.issue(idleRigSubagent)
		switch event {
		case "init", "stutter":
		case "running":
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true, Background: []string{"subagent"}})
			rig.awaitReported(rig.token(issue), "subagent")
		case "settled":
			rig.agents.setPlan(issue.key, string(issue.role), idleRigPlan{TakeTurn: true})
			rig.awaitReported(rig.token(issue), "")
		case "idle":
			if evidence.Number(t, want, "replacements") == 0 {
				held := rig.awaitHeld(issue, idleRigHeldPasses)
				if held.Detail != "subagent" || !rig.kube.pod(issue.pod) {
					return fmt.Errorf("whole daemon did not keep its pod for the reported subagent: %+v", held)
				}
			} else {
				rig.awaitReleased(issue)
			}
		default:
			return fmt.Errorf("interface gap: full daemon idle input %q", event)
		}
		if event == "idle" {
			present := rig.kube.pod(issue.pod)
			if present != (evidence.Number(t, want, "replacements") == 0) {
				return evidence.Difference("real Sandbox/launcher pod present", present, evidence.Number(t, want, "replacements") == 0)
			}
		}
		if event == "idle" && strings.TrimSpace(rig.logs.String()) == "" {
			return fmt.Errorf("whole daemon produced no decision log")
		}
		return nil
	})
}

// These are existing machine entry points, not calls to the future Disruption API.
func replayPodStopRows(t *testing.T, name string, steps int) {
	var rig *podUpdateRig
	role := claim.RoleImplementer
	evidence.Replay(t, name, steps, func(state modelreplay.State, event string, want modelreplay.Record) error {
		if state.Index == 0 {
			c := readyWorker(role)
			if name == "refresh_work" {
				c.contract = api.DaemonAPIVersion() - 1
			}
			rig = newPodUpdateRigWith(t, podUpdateRigOptions{}, c)
		}
		if at := podUpdateStart.Add(time.Duration(evidence.Number(t, want, "now")) * time.Second); at.After(rig.clock.Now()) {
			rig.clockAt(at)
		}
		token := rig.tokens[role]
		m, ok := rig.sup.Machine(token)
		if !ok {
			return fmt.Errorf("the real supervisor lost %s", token)
		}
		switch event {
		case "init", "stutter", "ten-minutes":
		case "running":
			rig.reportsBackgroundWork(role, "subagent")
		case "turn":
			rig.handle(role, supervise.StreamTurnStart{Claim: token})
		case "ask-leave", "ask-look", "direct":
			by := supervise.SuspendedByDaemon
			if event == "direct" {
				by = supervise.SuspendedByOperator
			}
			err := m.Handle(rig.ctx, supervise.RequestSuspend{Claim: token, By: by, Reason: "model " + event})
			if err != nil && !errors.Is(err, supervise.ErrSuspendHeld) {
				return err
			}
		case "refresh":
			c := rig.claimOf(role)
			loc := *c.Locator
			sandbox := *loc.Sandbox
			sandbox.Generation = c.Generation + 1
			loc.Sandbox = &sandbox
			loc.Incarnation = runtime.SandboxIncarnation(sandbox.PodUID, sandbox.Generation)
			rig.rt.ScriptResume(fake.SpawnResult{Locator: loc})
			if err := m.Handle(rig.ctx, supervise.StalePlugin{Claim: token, Trigger: "model"}); err != nil {
				return err
			}
		case "decide-stop":
			rig.settleAll()
			if got, expected := len(rig.rt.CallsOf("Suspend")), evidence.Number(t, want, "stopped"); got != expected {
				return evidence.Difference("stop-row physical Suspend calls", got, expected)
			}
		default:
			return fmt.Errorf("interface gap: stop-row input %q", event)
		}
		if event == "refresh" {
			starts := len(rig.rt.CallsOf("Resume")) + len(rig.rt.CallsOf("Spawn"))
			if starts != 0 {
				return evidence.Difference("refresh launches over reported running work", starts, 0)
			}
		}
		if event == "direct" && len(rig.rt.CallsOf("Suspend")) != evidence.Number(t, want, "stopped") {
			return evidence.Difference("direct stop calls", len(rig.rt.CallsOf("Suspend")), evidence.Number(t, want, "stopped"))
		}
		return nil
	})
}
