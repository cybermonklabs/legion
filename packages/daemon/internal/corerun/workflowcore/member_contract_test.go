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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func joinedContractRig(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, phase.Testing, nil)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := putContractPlan(ctx, tx, false,
			contractTask{id: "a", roles: []string{"tester", "reviewer"}},
			contractTask{id: "z", needs: []string{"a", "default"}, roles: []string{"planner"}}); err != nil {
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
	hasOccupant := func(s workflow.State, place int64) bool {
		return slices.ContainsFunc(s.RunningAgents, func(o workflow.AgentOccupant) bool {
			return o.Task == "a" && o.Place == place
		})
	}
	initial := r.load(workflow.Event{})
	if !initial.RunningAgentsKnown || !hasOccupant(initial, 1) || !hasOccupant(initial, 2) {
		t.Fatalf("snapshot before any wait: %+v, want a/1 and a/2", initial.RunningAgents)
	}
	line := initial.Tasks[0].Line[1]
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
		if !s.RunningAgentsKnown || !hasOccupant(s, 1) || hasOccupant(s, 2) {
			t.Fatalf("snapshot with a held joined member: %+v, want a/1 without a/2", s.RunningAgents)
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

func TestALoadReadsJoinedAgentsBackedByAnOweOrAnOpenRun(t *testing.T) {
	t.Parallel()
	r := joinedContractRig(t)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := standTask(ctx, tx, "default", record.TaskPlace{}, record.TaskDone); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update step_starts set run = 'ended'
			where issue = $1 and generation = 7 and task = 'default' and run = 'open'`, issueKey)
		return err
	})
	const testerClaim = "legion-legion-legion-208-tester"
	start := workflow.NewAwaitAgent(0, workflow.Owe{Task: "a", Place: 1, Phase: workflow.Testing, Role: workflow.Tester, Claim: testerClaim})
	r.apply("joined-start", start)
	started := r.load(workflow.Event{})
	tester := workflow.AgentOccupant{Task: "a", Place: 1, Agent: "tester", ClaimAgent: "tester"}
	reviewer := workflow.AgentOccupant{Task: "a", Place: 2, Agent: "reviewer", ClaimAgent: "reviewer"}
	testerOwe := slices.IndexFunc(started.Owed, func(o workflow.Owed) bool {
		return o.Task == tester.Task && o.Place == tester.Place && o.Claim == testerClaim
	})
	if testerOwe < 0 || !slices.Contains(started.RunningAgents, tester) {
		t.Fatalf("load after handoff: occupants = %+v, owes = %+v, want the tester at its owed key", started.RunningAgents, started.Owed)
	}
	owed := started.Owed[testerOwe].Effect
	r.apply(workflowcore.DeliveredKey(owed), workflow.NewDelivered(0, owed))
	// Without this run, the reviewer's occupant can be backed only by its owe.
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update step_starts set run = 'ended' where issue = $1 and generation = 7 and task = 'a'
			and kind = 'step' and place = 2 and run = 'open'`, issueKey)
		if err == nil && tag.RowsAffected() != 1 {
			t.Fatalf("ended %d reviewer runs, want one", tag.RowsAffected())
		}
		return err
	})
	loaded := r.load(workflow.Event{})
	if !slices.Contains(loaded.RunningAgents, tester) || !slices.Contains(loaded.RunningAgents, reviewer) ||
		len(loaded.OpenRuns) != 1 || loaded.OpenRuns[0].Task != tester.Task || loaded.OpenRuns[0].Place != tester.Place ||
		loaded.OpenRuns[0].Generation != loaded.Generation || loaded.OpenRuns[0].Claim != testerClaim ||
		len(loaded.Owed) != 1 || loaded.Owed[0].Task != reviewer.Task || loaded.Owed[0].Place != reviewer.Place ||
		loaded.Owed[0].Claim != "legion-legion-legion-208-reviewer" {
		t.Fatalf("reload: occupants = %+v, runs = %+v, owes = %+v, want a run-only tester and an owe-only reviewer",
			loaded.RunningAgents, loaded.OpenRuns, loaded.Owed)
	}
}

func TestAStaleJoinedLeadWaitDoesNotGiveItsAgentToTheSibling(t *testing.T) {
	t.Parallel()
	r := joinedContractRig(t)
	const testerClaim = "legion-legion-legion-208-tester"
	start := workflow.NewAwaitAgent(0, workflow.Owe{Task: "a", Place: 1, Phase: workflow.Testing, Role: workflow.Tester, Claim: testerClaim})
	r.apply("wait-in-old-generation", start)
	old := r.load(workflow.Event{})
	if len(old.AgentWaiters) != 1 || old.AgentWaiters[0].Task != "a" || old.AgentWaiters[0].Place != 1 ||
		old.AgentWaiters[0].Generation != 7 || old.AgentWaiters[0].Episode == 0 ||
		len(old.Owed) != 1 || old.Owed[0].Task != "a" || old.Owed[0].Place != 2 {
		t.Fatalf("old handoff: waits = %+v, owes = %+v, want the tester waiting and the distinct reviewer started", old.AgentWaiters, old.Owed)
	}
	owed := old.Owed[0].Effect
	r.apply(workflowcore.DeliveredKey(owed), workflow.NewDelivered(0, owed))

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		if err := standTask(ctx, tx, "default", record.TaskPlace{}, record.TaskDone); err != nil {
			return err
		}
		if err := record.NewStore().CarryPlan(ctx, tx, issueKey, 7, 8, true); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update plan_steps set agent_key = 'k', agent = 'tester'
			where issue = $1 and generation = 8 and task = 'a' and position in (1, 2)`, issueKey); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update issues set generation = 8 where key = $1`, issueKey)
		return err
	})
	before := r.load(start)
	head := workflow.AgentOccupant{Task: "a", Place: 1, Agent: "tester", ClaimAgent: "tester"}
	if before.Generation != 8 || !slices.Contains(before.RunningAgents, head) || len(before.AgentWaiters) != 1 ||
		before.AgentWaiters[0].Task != "a" || before.AgentWaiters[0].Place != 1 || before.AgentWaiters[0].Generation != 7 ||
		before.AgentWaiters[0].Episode != old.AgentWaiters[0].Episode || len(before.Owed) != 0 ||
		slices.ContainsFunc(before.OpenRuns, func(run workflow.OpenRun) bool { return run.Generation == 8 }) ||
		before.Tasks[0].Line[1].Agent != head.Agent {
		t.Fatalf("new handoff did not load the unbacked lead beside its stale wait: occupants = %+v, waits = %+v, owes = %+v, runs = %+v",
			before.RunningAgents, before.AgentWaiters, before.Owed, before.OpenRuns)
	}
	result := r.apply("handoff-in-new-generation", start)
	for _, e := range workflowEffects(result.Effects) {
		if e.Kind == workflow.EffectOweTask && e.Owe.Task == "a" && e.Owe.Place == 2 {
			t.Fatalf("handoff started the sibling on the pending lead's agent: %+v", e.Owe)
		}
	}
	after := r.load(workflow.Event{})
	var leadStarted, siblingStarted bool
	for _, run := range after.OpenRuns {
		if run.Generation == 8 && run.Task == "a" {
			leadStarted = leadStarted || run.Place == 1
			siblingStarted = siblingStarted || run.Place == 2
		}
	}
	if !leadStarted || siblingStarted {
		t.Fatalf("new generation runs = %+v, want the lead on its agent without the sibling", after.OpenRuns)
	}
}

func TestAStaleJoinedReportDoesNotReoweTheLeadsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, agent, refusal            string
		wait, solo, taken, blank, reowe bool
	}{
		{name: "shared", agent: "planner", refusal: "HANDOFF_STALE_ENTRY"},
		{name: "already waiting", agent: "planner", refusal: "HANDOFF_STALE_ENTRY", wait: true},
		{name: "unjoined", agent: "planner", refusal: "HANDOFF_NOT_CURRENT_PHASE", solo: true},
		{name: "already reported", agent: "implementer", refusal: "HANDOFF_STALE_ENTRY", taken: true},
		{name: "unnamed historical agent", refusal: "HANDOFF_STALE_ENTRY", blank: true},
		{name: "distinct", agent: "implementer", refusal: "HANDOFF_STALE_ENTRY", reowe: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, phase.Planning, nil)
			const planner = "legion-legion-legion-208-planner"
			const implementer = "legion-legion-legion-208-implementer"
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, false, contractTask{id: "a", roles: []string{"planner", "implementer"}}); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "default", record.TaskPlace{}, record.TaskDone); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "a", contractStep(1), record.TaskRunning); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update plan_steps set agent_key = 'k' where issue = $1 and generation = 7 and task = 'a' and position = 1`, issueKey); err != nil {
					return err
				}
				key := "k"
				if tc.reowe || tc.taken || tc.blank {
					key = "other"
				}
				if _, err := tx.Exec(ctx, `update plan_steps set together = true, agent_key = $2, agent = $3
					where issue = $1 and generation = 7 and task = 'a' and position = 2`, issueKey, key, tc.agent); err != nil {
					return err
				}
				records := record.NewStore()
				task, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "a")
				if err != nil {
					return err
				}
				_, err = records.StartRun(ctx, tx, task, contractStep(1), record.RunStart{
					Claim: planner, StartedAt: epoch, Entry: record.RunEntry{Entry: 1, Task: "Plan a.", Given: "Plan a."},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: "a", Step: 1,
							Kind: record.PlaceStep, Role: "planner", Agent: planner, Generation: 7, StartedAt: &epoch}
					},
				})
				return err
			})
			r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Old work.", Given: "Old work."})
			r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 2, Task: "Current work.", Given: "Current work."})
			if tc.wait {
				r.apply("wait-for-lead", workflow.NewAwaitAgent(0, workflow.Owe{Task: "a", Place: 1, Phase: workflow.Planning, Role: workflow.Planner, Claim: planner}))
			}
			if tc.solo {
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `update plan_steps set together = false
						where issue = $1 and generation = 7 and task = 'a' and position = 2`, issueKey)
					return err
				})
			}
			if tc.taken {
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					return record.NewStore().SetJoinReports(ctx, tx, issueKey, 7, "a", []int{2}, 0)
				})
			}
			report := workflow.Report{Key: "stale-implementer", Claim: implementer, Role: workflow.Implementer, Task: "a",
				Generation: 7, Serving: 7, Entry: 1, Commit: "old", Body: `{"head":"old"}`, Record: "rec-old", Version: 1, Session: "ses-implementer"}
			event := workflow.NewReport(0, report)
			before := r.load(event)
			site, found := workflow.ReportSiteOf(before, report)
			leadRuns := slices.ContainsFunc(before.OpenRuns, func(run workflow.OpenRun) bool {
				return run.Task == "a" && run.Place == 1 && run.Generation == 7 && run.Claim == planner
			})
			if !found || site.Entry.Entry != 2 || site.Entry.Place != 2 || !leadRuns || len(before.Owed) != 0 {
				t.Fatalf("load did not give the live lead and historical entry 2: report site = %+v, open runs = %+v, owes = %+v",
					site, before.OpenRuns, before.Owed)
			}
			memberRow := slices.IndexFunc(before.RunningAgents, func(o workflow.AgentOccupant) bool {
				return o.Task == "a" && o.Place == 2
			})
			if (memberRow >= 0) != (!tc.wait && !tc.solo && !tc.taken) {
				t.Fatalf("the load gave an unexpected member row: %+v", before.RunningAgents)
			}
			if memberRow >= 0 && (before.RunningAgents[memberRow].ClaimAgent == "") != tc.blank {
				t.Fatalf("the load gave an unexpected claim agent: %+v", before.RunningAgents[memberRow])
			}
			if tc.wait != slices.ContainsFunc(before.AgentWaiters, func(w workflow.AgentWaiter) bool {
				return w.Task == "a" && w.Place == 2 && w.Generation == 7 && w.Episode != 0 && w.Claim == implementer &&
					w.Agent == "planner" && w.ClaimAgent == "implementer" && w.Start.Phase == workflow.Implementing
			}) {
				t.Fatalf("want a current implementer wait only in the held control, got %+v", before.AgentWaiters)
			}
			got := r.apply(report.Key, event)
			answer := workflowcore.AnswerOf(got)
			if answer.Refusal == nil || answer.Refusal.Code != tc.refusal || answer.Recorded {
				t.Fatalf("stale report answer = %+v, want an unspent %s", answer, tc.refusal)
			}
			after := r.load(workflow.Event{})
			effects := workflowEffects(got.Effects)
			resent := slices.ContainsFunc(effects, func(f workflow.Effect) bool {
				return f.Kind == workflow.EffectOweEntry && f.Owe.Task == "a" && f.Owe.Place == 2 && f.Owe.Entry == 2
			})
			if tc.reowe != resent || (!tc.reowe && len(after.Owed) != 0) || (tc.reowe && len(after.Owed) != 1) {
				t.Fatalf("stale report effects = %+v, kept owes = %+v; want re-owe only for the distinct-agent control", effects, after.Owed)
			}
		})
	}
}
