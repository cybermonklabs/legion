package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// The requesting implementer would use the same physical claim as the terminal run, even when
// that run's planned agent was different. The issue displays the implementer's earlier phase.
func TestTerminalRunOwnsTheAgentOnlyWhileItsWorkIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                      string
		kind                                      string
		role                                      claim.Role
		matchingPlan, waitBefore, ended, wantWait bool
	}{
		{name: "retro whose planned agent agrees with the stored claim", kind: record.PlaceRetro, role: claim.RoleImplementer, matchingPlan: true, wantWait: true},
		{name: "retro on a different stored claim", kind: record.PlaceRetro, role: claim.RoleImplementer, wantWait: true},
		{name: "merger on a different stored claim", kind: record.PlaceMerge, role: claim.RoleMerger, wantWait: true},
		{name: "past the actual end of the retro", kind: record.PlaceRetro, role: claim.RoleImplementer, ended: true},
		{name: "past the actual end of the merge", kind: record.PlaceMerge, role: claim.RoleMerger, ended: true},
		{name: "before the child-waited retro started", kind: record.PlaceRetro, role: claim.RoleImplementer, matchingPlan: true, waitBefore: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, phase.Implementing, nil)
			token, err := claim.AgentToken("legion", issueKey, "worker-shared")
			if err != nil {
				t.Fatal(err)
			}
			owner, err := claim.NewToken("legion", issueKey, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			terminalPlanAgent := claim.Agent("worker-from-the-plan")
			if tc.matchingPlan {
				terminalPlanAgent = "worker-shared"
			}
			var b record.TaskID
			place := record.TaskPlace{Kind: tc.kind}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				open, err := records.OpenRuns(ctx, tx, []string{issueKey})
				if err != nil {
					return err
				}
				for _, run := range open {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				if err := records.DeletePlan(ctx, tx, issueKey, 7); err != nil {
					return err
				}
				if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1,
					ArtifactID: "terminal-occupancy", Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: epoch},
					[]record.PlanTask{
						{Issue: issueKey, Generation: 7, Task: "a", PlanVersion: 1, BlockText: "Build a.", State: record.TaskRunning,
							Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
						{Issue: issueKey, Generation: 7, Task: "default", PlanVersion: 1, BlockText: "Integrate.", Needs: []string{"a"},
							Merges: true, State: record.TaskRunning, Place: place},
					}, []record.PlanStep{
						{Issue: issueKey, Generation: 7, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "worker-shared"},
						{Issue: issueKey, Generation: 7, Task: "default", Position: 1, Role: "implementer", Type: "implementation", Agent: terminalPlanAgent},
					}); err != nil {
					return err
				}
				b, err = recordtest.TaskOf(ctx, tx, records, issueKey, 7, "default")
				if err != nil {
					return err
				}
				if tc.waitBefore {
					issue, err := records.Issue(ctx, tx, issueKey)
					if err != nil {
						return err
					}
					const child = "LEGION-209"
					if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: child, Project: "LEGION", Seq: 1,
						Status: record.Carry("todo"), Parent: record.Carry(issueKey)}); err != nil {
						return err
					}
					issue.SetChildrenWait(&record.ChildrenWait{Owner: b, Start: phase.Retro, Since: epoch, Children: []string{child}})
					return recordtest.WriteIssue(ctx, tx, records, *issue)
				}
				run, err := records.StartRun(ctx, tx, b, place, record.RunStart{Claim: token, StartedAt: epoch,
					Entry: record.RunEntry{Entry: 7, Task: "Finish the integration."}, Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{Task: b.String(), Kind: ref.Kind(), Role: string(tc.role), Agent: string(token), Generation: 7, StartedAt: &epoch}
					}})
				if err != nil {
					return err
				}
				if run.Ref.Place() != place.StepPlace("default") || run.Ref.Generation() != 7 || run.Role != tc.role || run.Claim != token || run.Entry.Entry != 7 {
					t.Fatalf("terminal run = %+v; want default/%s, %s, %s, generation 7, entry 7", run, tc.kind, tc.role, token)
				}
				if !tc.ended {
					return nil
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
				return records.MoveTask(ctx, tx, b, place, record.TaskDone)
			})
			event := workflow.NewAwaitAgent(100, workflow.Owe{Claim: string(token), Role: workflow.Implementer,
				Task: "a", Place: 1, Phase: workflow.Implementing})
			input := r.load(event)
			if !input.RunningAgentsKnown || input.Generation != 7 {
				t.Fatalf("core loaded the wrong record: generation %d, authoritative agents %t", input.Generation, input.RunningAgentsKnown)
			}
			_, effects := workflow.Step(input, event)
			var owes, waits int
			for _, effect := range effects {
				if effect.Owe.Task != "a" || effect.Owe.Place != 1 || effect.Owe.Claim != string(token) || effect.Owe.Role != workflow.Implementer {
					continue
				}
				switch effect.Kind {
				case workflow.EffectOweTask:
					owes++
				case workflow.EffectAwaitAgent:
					waits++
				}
			}
			if (tc.wantWait && (waits != 1 || owes != 0)) || (!tc.wantWait && (waits != 0 || owes != 1)) {
				t.Fatalf("terminal %s, occupants %+v: starts=%d waits=%d, want wait %t; effects %+v", tc.kind, input.RunningAgents, owes, waits, tc.wantWait, effects)
			}
		})
	}
}
