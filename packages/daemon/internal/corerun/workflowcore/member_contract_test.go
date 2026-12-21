package workflowcore_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func joinedContractRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, phase.Testing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false, contractTask{id: "a", roles: []string{"tester", "reviewer"}}); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_steps set together = true where issue = $1 and generation = 7 and task = 'a' and position = 2`, issueKey); err != nil {
			return err
		}
		return standTask(ctx, tx, "a", contractStep(1), record.TaskRunning)
	})
	return r
}

type memberSnapshotStore struct {
	record.Store
	unordered bool
}

func (s memberSnapshotStore) RunningSteps(ctx context.Context, tx pgx.Tx, issue record.Issue, stands record.PhaseCopy) ([]record.RunningStep, error) {
	steps, err := s.Store.RunningSteps(ctx, tx, issue, stands)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(steps, func(step record.RunningStep) bool { return step.Task == "a" && step.At.Position == 2 })
	if i < 0 {
		return nil, fmt.Errorf("fixture has no running member of task a at place 2: %v", steps)
	}
	if s.unordered {
		return append(steps, steps[0]), nil
	}
	steps[i].Agent = "other-reviewer"
	return steps, nil
}

func expectMemberLoadRefusal(t *testing.T, unordered bool, want string) {
	t.Helper()
	r := joinedContractRig(t)
	control := r.load(workflow.Event{})
	i := slices.IndexFunc(control.RunningAgents, func(o workflow.AgentOccupant) bool { return o.Task == "a" && o.Place == 2 })
	if i < 0 || !control.Tasks[0].Line[1].Together || control.RunningAgents[i].Agent != control.Tasks[0].Line[1].Agent {
		t.Fatalf("control has no matching occupant of the joined place: tasks = %+v, occupants = %+v", control.Tasks, control.RunningAgents)
	}
	records := record.NewStore()
	flow := engine.New(records, engine.Config{Project: "LEGION"}, slog.New(slog.DiscardHandler), workflowtest.Core)
	adapter := workflowcore.New(memberSnapshotStore{Store: records, unordered: unordered}, flow)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := adapter.Load(ctx, tx, issueKey, workflow.Event{}, corerun.Kept[workflow.Effect]{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("load with the malformed member snapshot: %v, want a refusal naming %q", err, want)
		}
		return nil
	})
}

func TestALoadRefusesAMemberOccupantWithAnotherLogicalAgent(t *testing.T) {
	t.Parallel()
	expectMemberLoadRefusal(t, false, `task a at joined place 2 has logical agent "other-reviewer"`)
}

func TestALoadRefusesAnUnorderedMemberOccupantSnapshot(t *testing.T) {
	t.Parallel()
	expectMemberLoadRefusal(t, true, "running agent snapshot is not in strict task and place order")
}

func TestALoadRefusesAMemberWhoseStartIsOwedAndHeld(t *testing.T) {
	t.Parallel()
	r := joinedContractRig(t)
	line := r.load(workflow.Event{}).Tasks[0].Line[1]
	if !line.Together || line.Claim == "" {
		t.Fatalf("fixture has no joined member claim: %+v", line)
	}
	claimAgent := line.ClaimAgent
	if claimAgent == "" {
		claimAgent = line.Claim
	}
	start := workflow.Owe{Claim: line.Claim, Task: "a", Place: 2, Role: line.Role, Phase: line.Phase}
	waited := workflow.Effect{ID: 1, Kind: workflow.EffectAwaitAgent, Owe: start,
		AgentWait: workflow.AgentWaitIdentity{Generation: 7, Agent: line.Agent, ClaimAgent: claimAgent}}
	owed := workflow.Effect{ID: 2, Kind: workflow.EffectOweTask, Owe: start}
	owed.Owe.Entry = 1
	waitID := composed.ID{Kind: "start", Subject: fmt.Sprintf("%s/a/2/%s/agent-wait", issueKey, line.Role), Episode: 1}
	stepID := composed.ID{Kind: "step", Subject: fmt.Sprintf("%s/a/2/%s/1", issueKey, line.Role), Episode: 2}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		controlTable, err := json.Marshal(composed.WorkflowState{Table: composed.Table{Entries: []composed.Entry{{ID: waitID}}}})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state) values ($1, 'LEGION', $2)`, workflowcore.Name, controlTable); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
			values ($1, 'LEGION', $2, 7, $3, $4, $5)`, workflowcore.Name, issueKey, waitID.Kind, waitID.Subject, waitID.Episode); err != nil {
			return err
		}
		keep := corerun.Kept[workflow.Effect]{Minted: core.EffectID(2), Effects: []workflow.Effect{waited, owed}}
		adapter := r.adapter()
		s, err := adapter.Load(ctx, tx, issueKey, workflow.Event{}, keep)
		if err != nil || len(s.AgentWaiters) != 1 || s.AgentWaiters[0].Episode != 1 || len(s.Owed) != 0 {
			t.Fatalf("load with the held start alone: %v, waiters %v, owes %v", err, s.AgentWaiters, s.Owed)
		}
		table, err := json.Marshal(composed.WorkflowState{Table: composed.Table{Entries: []composed.Entry{{ID: waitID}, {ID: stepID}}}})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update core_obligation_tables set state = $2 where core = $1 and project = 'LEGION'`, workflowcore.Name, table); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
			values ($1, 'LEGION', $2, 7, $3, $4, $5)`, workflowcore.Name, issueKey, stepID.Kind, stepID.Subject, stepID.Episode); err != nil {
			return err
		}
		_, err = adapter.Load(ctx, tx, issueKey, workflow.Event{}, keep)
		if err == nil || !strings.Contains(err.Error(), "task a at joined place 2 has both a held start and an owed start") {
			t.Fatalf("load with both the held start and its owe: %v, want refusal naming task a and place 2", err)
		}
		return nil
	})
}

func TestALoadRefusesTwoWaitsAtOneJoinedMember(t *testing.T) {
	t.Parallel()
	r := joinedContractRig(t)
	line := r.load(workflow.Event{}).Tasks[0].Line[1]
	if !line.Together || line.Claim == "" {
		t.Fatalf("fixture has no joined member claim: %+v", line)
	}
	claimAgent := line.ClaimAgent
	if claimAgent == "" {
		claimAgent = line.Claim
	}
	start := workflow.Owe{Claim: line.Claim, Task: "a", Place: 2, Role: line.Role, Phase: line.Phase}
	wait := workflow.Effect{ID: 1, Kind: workflow.EffectAwaitAgent, Owe: start,
		AgentWait: workflow.AgentWaitIdentity{Generation: 7, Agent: line.Agent, ClaimAgent: claimAgent}}
	kept := corerun.Kept[workflow.Effect]{Minted: 2, Effects: []workflow.Effect{wait, wait}}
	kept.Effects[1].ID = 2
	id := composed.ID{Kind: "start", Subject: fmt.Sprintf("%s/a/2/%s/agent-wait", issueKey, line.Role), Episode: 1}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		entries := []composed.Entry{{ID: id}}
		insertWait := func(id composed.ID) error {
			table, err := json.Marshal(composed.WorkflowState{Table: composed.Table{Entries: entries}})
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `insert into core_obligation_tables (core, project, state)
				values ($1, 'LEGION', $2) on conflict (core, project) do update set state = excluded.state`,
				workflowcore.Name, table); err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `insert into core_live_obligations (core, project, issue, generation, kind, subject, episode)
				values ($1, 'LEGION', $2, 7, $3, $4, $5)`, workflowcore.Name, issueKey, id.Kind, id.Subject, id.Episode)
			return err
		}
		if err := insertWait(id); err != nil {
			return err
		}
		adapter := r.adapter()
		s, err := adapter.Load(ctx, tx, issueKey, workflow.Event{}, kept)
		if err != nil || len(s.AgentWaiters) != 1 || s.AgentWaiters[0].Episode != 1 || len(s.Owed) != 0 {
			t.Fatalf("load with one member wait: %v, waiters %v, owes %v", err, s.AgentWaiters, s.Owed)
		}
		id.Episode = 2
		entries = append(entries, composed.Entry{ID: id})
		if err := insertWait(id); err != nil {
			return err
		}
		s, err = adapter.Load(ctx, tx, issueKey, workflow.Event{}, kept)
		want := fmt.Sprintf("task a at joined place 2 has two held starts for role %s", line.Role)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("load with a second member wait: %v, waiters %v, want refusal naming %q", err, s.AgentWaiters, want)
		}
		return nil
	})
}

func TestALoadRefusesAnOrdinaryAgentWaitAtAJoinedPlace(t *testing.T) {
	t.Parallel()
	r := joinedContractRig(t)
	adapter := r.adapter()
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update plan_steps set together = false where
			issue = $1 and generation = 7 and task = 'a' and position = 2`, issueKey); err != nil {
			return err
		}
		now := r.clock.Now()
		if err := record.NewStore().SetStepWait(ctx, tx, issueKey, 7, "a", record.StepWaitAgent, &now); err != nil {
			return err
		}
		s, err := adapter.Load(ctx, tx, issueKey, workflow.Event{}, corerun.Kept[workflow.Effect]{})
		i := slices.IndexFunc(s.Tasks, func(task workflow.Task) bool { return task.ID == "a" })
		if err != nil || i < 0 || s.Tasks[i].Wait != workflow.WaitAgent || s.Tasks[i].At != 1 || s.Tasks[i].Line[1].Together {
			t.Fatalf("load with an ordinary agent wait outside a group: %v, tasks %v", err, s.Tasks)
		}
		if _, err := tx.Exec(ctx, `update plan_steps set together = true where
			issue = $1 and generation = 7 and task = 'a' and position = 2`, issueKey); err != nil {
			return err
		}
		_, err = adapter.Load(ctx, tx, issueKey, workflow.Event{}, corerun.Kept[workflow.Effect]{})
		const want = "task a at joined place 1 has a task-level agent wait"
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("load with an ordinary agent wait at a joined place: %v, want refusal naming %q", err, want)
		}
		return nil
	})
}
