package workflowcore_test

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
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
				if err := putContractPlan(ctx, tx, false,
					contractTask{id: "a", roles: []string{"planner", "implementer"}},
					contractTask{id: "z", needs: []string{"a", "default"}, roles: []string{"planner"}}); err != nil {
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

func TestAStaleJoinedSuffixReportDoesNotReoweBesideItsOwnedWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		wait, removeReserved bool
	}{
		{name: "older claim still owns the wait", wait: true, removeReserved: true},
		{name: "still-valid wait", wait: true},
		{name: "no member wait", removeReserved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, phase.Implementing, nil)
			records := record.NewStore()
			const implementer = "legion-legion-legion-208-implementer"
			const checker = "legion-legion-legion-208-checker"
			const lint = "legion-legion-legion-208-lint"
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if err := putContractPlan(ctx, tx, false,
					contractTask{id: "a", roles: []string{"planner", "implementer"}},
					contractTask{id: "b", roles: []string{"tester"}},
					contractTask{id: "c", roles: []string{"implementer"}},
					contractTask{id: "z", needs: []string{"a", "b", "c", "default"}, roles: []string{"planner"}}); err != nil {
					return err
				}
				if err := standTask(ctx, tx, "default", record.TaskPlace{}, record.TaskDone); err != nil {
					return err
				}
				seeded, err := records.OpenRuns(ctx, tx, []string{issueKey})
				if err != nil {
					return err
				}
				for _, run := range seeded {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
				}
				// A return can stand at the last member of a join. "checker" is its
				// retained agent name, not the role of the step.
				for _, task := range []string{"a", "b", "c"} {
					place := 1
					if task == "a" {
						place = 2
					}
					if err := standTask(ctx, tx, task, contractStep(place), record.TaskRunning); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(ctx, `update plan_steps set together = true, agent = 'checker', agent_key = 'owner-test'
					where issue = $1 and generation = 7 and task = 'a' and position = 2`, issueKey); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update plan_steps set agent = 'lint', agent_key = 'lint'
					where issue = $1 and generation = 7 and task in ('b', 'c')`, issueKey); err != nil {
					return err
				}
				holder, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "b")
				if err != nil {
					return err
				}
				_, err = records.StartRun(ctx, tx, holder, contractStep(1), record.RunStart{
					Claim: lint, StartedAt: epoch, Entry: record.RunEntry{Entry: 1, Task: "Check.", Given: "Check."},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: "b", Step: 1,
							Kind: record.PlaceStep, Role: "tester", Agent: lint, Generation: 7, StartedAt: &epoch}
					},
				})
				if err != nil {
					return err
				}
				waiter, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "c")
				if err != nil {
					return err
				}
				prior := epoch.Add(-2 * time.Hour)
				run, err := records.StartRun(ctx, tx, waiter, contractStep(1), record.RunStart{
					Claim: implementer, StartedAt: prior, Entry: record.RunEntry{Entry: 1, Task: "Prior work.", Given: "Prior work."},
					Record: func(ref record.StepRef) record.StepRecord {
						return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: "c", Step: 1,
							Kind: record.PlaceStep, Role: "implementer", Agent: implementer, Generation: 7, StartedAt: &prior}
					},
				})
				if err != nil {
					return err
				}
				_, _, err = records.EndRun(ctx, tx, run.Ref, "")
				return err
			})
			r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Old work.", Given: "Old work."})
			r.seedEntry(claim.RoleImplementer, record.RunEntry{Entry: 2, Task: "Current work.", Given: "Current work."})

			flowOf := func(reserved bool) *engine.Engine {
				roles := plan.BuiltinRoles()
				if reserved {
					roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
				}
				return engine.New(records, engine.Config{Project: "LEGION", Clock: r.clock.Now,
					Deployment: plan.Deployment{Roles: roles}}, slog.New(slog.DiscardHandler), workflowtest.Core)
			}
			old := flowOf(true)
			oldAdapter := workflowcore.New(records, old)
			oldEvents := workflowcore.NewEvents(workflowcore.Runner(r.facts, oldAdapter).WithClock(r.clock), oldAdapter)
			await := func(task string, place int) {
				t.Helper()
				if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.facts, func(ctx context.Context, tx pgx.Tx) error {
					ctx = old.OpenFact(ctx)
					got, err := oldEvents.Start(ctx, tx, issueKey, "wait:"+task, task, []record.TaskPlace{contractStep(place)},
						false, "Resume the standing step.", record.WaitedStart{})
					if err != nil {
						return err
					}
					if !slices.Equal(got, []record.StartAnswer{record.StartWaits}) {
						t.Fatalf("the old deployment answered %s's start with %v, want a wait", task, got)
					}
					return old.SettleFact(ctx, tx)
				}); err != nil {
					t.Fatal(err)
				}
			}
			// c waits behind b on lint. Its queued implementer claim holds a back
			// without taking over the reporting claim's historical run.
			await("c", 1)
			if tc.wait {
				r.clock.Advance(time.Second)
				await("a", 2)
			}
			flow := flowOf(!tc.removeReserved)
			adapter := workflowcore.New(records, flow)
			report := workflow.Report{Key: "stale-joined-suffix", Claim: implementer, Role: workflow.Implementer, Task: "a",
				Generation: 7, Serving: 7, Entry: 1, Commit: "old", Body: `{"head":"old"}`, Record: "rec-old", Version: 1, Session: "ses-implementer"}
			event := workflow.NewReport(0, report)
			var before workflow.State
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				if _, err := flow.OpenUncountedRuns(ctx, tx); err != nil {
					return err
				}
				reportRun, ok, err := records.RunOfClaim(ctx, tx, issueKey, 7, implementer)
				if err != nil {
					return err
				}
				if !ok || reportRun.Ref.Place() != contractStep(2).StepPlace("a") || reportRun.Entry.Entry != 2 {
					t.Fatalf("the report route picked %+v, want a/2's historical entry 2", reportRun)
				}
				kept, err := keptOf(ctx, tx)
				if err != nil {
					return err
				}
				before, err = adapter.Load(flow.OpenFact(ctx), tx, issueKey, event, kept)
				return err
			})
			wantClaim, wantClaimAgent := implementer, "implementer"
			if tc.removeReserved {
				wantClaim, wantClaimAgent = checker, "checker"
			}
			task := before.Tasks[0]
			if task.ID != "a" || task.At != 2 || !task.Line[1].Together || task.Line[1].Claim != wantClaim ||
				!slices.Contains(before.RunningAgents, workflow.AgentOccupant{Task: "a", Place: 2, Agent: "checker", ClaimAgent: wantClaimAgent}) ||
				slices.ContainsFunc(before.AgentWaiters, func(w workflow.AgentWaiter) bool {
					return w.Task == "a" && w.Place == 2 && w.Generation == before.Generation && w.Episode != 0 && w.Claim == implementer
				}) != tc.wait {
				t.Fatalf("load did not preserve the tail and its expected retained starts: task = %+v, occupants = %+v, waits = %+v",
					task, before.RunningAgents, before.AgentWaiters)
			}
			if !slices.ContainsFunc(before.AgentWaiters, func(w workflow.AgentWaiter) bool {
				return w.Task == "c" && w.Place == 1 && w.Generation == before.Generation && w.Episode != 0 && w.Claim == implementer
			}) {
				t.Fatalf("the load lost the independent wait of c: %+v", before.AgentWaiters)
			}
			runner := workflowcore.Runner(r.facts, adapter).WithClock(r.clock)
			got, err := runner.Apply(t.Context(), issueKey, report.Key, workflowcore.Event(issueKey, event))
			if err != nil {
				t.Fatal(err)
			}
			answer := workflowcore.AnswerOf(got)
			if answer.Refusal == nil || answer.Refusal.Code != "HANDOFF_STALE_ENTRY" {
				t.Fatalf("report = %+v, want the stale-entry refusal", answer)
			}
			resent := slices.ContainsFunc(workflowEffects(got.Effects), func(e workflow.Effect) bool {
				return e.Kind == workflow.EffectOweEntry && e.Owe.Task == "a" && e.Owe.Place == 2 && e.Owe.Entry == 2
			})
			if resent == tc.wait {
				t.Fatalf("resend = %t for member with owned wait = %t, effects = %+v", resent, tc.wait, got.Effects)
			}
		})
	}
}
