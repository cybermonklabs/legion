package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func TestTheControllerTakesTheWayOfTheSettingBetweenTurnsOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		byCommand      bool
		ran, told      bool
		state          supervise.ClaimState
		paused, resume bool
	}{
		{name: "an idle controller moves", byCommand: true, state: supervise.StateIdle, resume: true},
		{name: "a controller in its turn stays", byCommand: true, state: supervise.StateWorking},
		{name: "a pause holds the controller", byCommand: true, state: supervise.StateIdle, paused: true},
		{name: "a controller that runs as it is set stays", byCommand: true, ran: true, told: true, state: supervise.StateIdle},
		{name: "an idle controller moves back", ran: true, told: true, state: supervise.StateIdle, resume: true},
		{name: "a controller whose launcher has said no state stays", ran: true, state: supervise.StateIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			k, sup, rt, logs := keptController(t, supervise.Claim{State: tc.state, Session: "ses_controller"})
			sup.deps.Paused = func() (int64, bool) { return 1, tc.paused }
			runs := newTaskwayRuns()
			runs.agents, runs.runs = taskway.NewAgents(), taskway.NewRegistry()
			c := controllerOf(t, sup)
			if tc.ran {
				runs.runs.Ordered(c.Token, taskway.Run{Generation: c.Generation})
			}
			if tc.told {
				runs.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation})
			}
			s := &supervision{supervisor: sup, log: quietLogger(), plan: plan{agentRuns: runs, agentProgramOf: func(role claim.Role) string {
				if tc.byCommand && role == claim.RoleController {
					return shimwire.AgentProgramOhMyPi
				}
				return ""
			}}}
			k.moves = s.controllerMoves

			keepOnce(t, k)
			keepOnce(t, k)
			if !tc.resume {
				wantUntouched(t, sup, rt, tc.state, "ses_controller")
				return
			}
			wantResumed(t, rt, logs)
			if lines := linesOf(t, logs, controllerMovesLine); len(lines) != 1 || lines[0]["claim"] != string(c.Token) {
				t.Errorf("the lines of the controller's move are %+v, want one that names it", lines)
			}
		})
	}
}
