package workflowcore_test

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// mergedHandoffRig is a plan of one task, default, standing running and idle at its own merge, its
// pull request already merged and not into another issue's branch, as the record loads it: the
// default task's merge occupant among the running agents (the record reads a task at its merge as
// running there). It answers the rig, the loaded state, and the merger's start of that merge, which
// the engine's start hands to the core.
func mergedHandoffRig(t *testing.T) (*rig, workflow.State, workflow.Owe) {
	t.Helper()
	r := newRig(t, phase.Merging, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, true, contractTask{id: "default", roles: []string{"implementer", "reviewer"}}); err != nil {
			return err
		}
		return standTask(ctx, tx, "default", contractMerge, record.TaskRunning)
	})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestMerged, HeadSHA: "h4", Base: "main"})
	s := r.load(workflow.Event{Kind: workflow.EventAwaitAgent})
	if s.CloseHeld || len(s.Tasks) != 1 || !s.RunningAgentsKnown || len(s.AgentWaiters) != 0 || len(s.Owed) != 0 {
		t.Fatalf("the load = close held %v, tasks %+v, running agents known %v, waiters %+v, owed %+v; this case proves nothing",
			s.CloseHeld, s.Tasks, s.RunningAgentsKnown, s.AgentWaiters, s.Owed)
	}
	a := s.Tasks[0]
	if a.ID != "default" || a.State != workflow.TaskRunning || a.Wait != "" || a.PullState != workflow.PullRequestMerged ||
		a.PullMergedIntoIssueBase || a.At < 1 || a.At > int64(len(a.Line)) || a.Line[a.At-1].Phase != workflow.Merging {
		t.Fatalf("the load = %+v, want default idle at the merge of its merged pull request; this case proves nothing", a)
	}
	if !slices.ContainsFunc(s.RunningAgents, func(o workflow.AgentOccupant) bool { return o.Task == a.ID && o.Place == a.At }) {
		t.Fatalf("the load holds no merge occupant of default: %+v; this case proves nothing", s.RunningAgents)
	}
	merger := a.Line[a.At-1]
	return r, s, workflow.Owe{Task: a.ID, Place: a.At, Role: merger.Role, Phase: merger.Phase, Claim: merger.Claim}
}

// The engine's start of the merger of a task already at its own merge, whose pull request GitHub
// merged, hands the start to the core (await_agent), and the core takes that merge: the task stands
// in verifying, the one effect is take_merge, and the take releases the task's merge occupant, so
// no running agent of the task stays behind to hold the merger's agent. Its control is the same
// hand-off with no occupant loaded, which passes on either side of the fix.
func TestAHandedOffTakeOfAMergeDropsTheTasksRunningOccupant(t *testing.T) {
	_, loaded, start := mergedHandoffRig(t)
	event := workflow.NewAwaitAgent(1, start)
	control := loaded
	control.RunningAgents = nil
	for _, tc := range []struct {
		name  string
		state workflow.State
	}{
		{name: "control: no occupant loaded", state: control},
		{name: "the loaded merge occupant", state: loaded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after, effects := workflow.Step(tc.state, event)
			if after.Tasks[0].State != workflow.TaskVerifying || len(effects) != 1 || effects[0].Kind != workflow.EffectTakeMerge {
				t.Fatalf("the hand-off took no merge: tasks %+v, effects %+v", after.Tasks, effects)
			}
			if slices.ContainsFunc(after.RunningAgents, func(o workflow.AgentOccupant) bool { return o.Task == start.Task }) {
				t.Fatalf("the hand-off took default's merge and kept its merge occupant: %+v", after.RunningAgents)
			}
		})
	}
}

// The same hand-off through the carriers (workflowcore.Events.Start): the take's carrier finds the
// take's move, which Save leaves to it although the task stood at that place already, and enters
// the merge, so the start answers no error.
func TestTheCarrierTakesAMergeHandedOffAtTheTasksOwnMerge(t *testing.T) {
	r, _, start := mergedHandoffRig(t)
	events := workflowcore.NewEvents(r.runner(), r.adapter())
	r.transact(func(ctx context.Context, tx pgx.Tx) error {
		_, err := events.Start(ctx, tx, issueKey, "merged-handoff", start.Task, contractMerge, false, "", record.WaitedStart{})
		return err
	})
}
