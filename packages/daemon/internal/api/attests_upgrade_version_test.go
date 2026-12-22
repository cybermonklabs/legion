package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestRegisterPlanKeepsBackfilledAttestsAcrossVersions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		transitive bool
		explicit   bool
		running    bool
		dropB      bool
	}{
		{name: "omit direct targets", running: true},
		{name: "omit transitive targets", transitive: true, running: true},
		{name: "clear while running", explicit: true, running: true},
		{name: "clear before integration starts", explicit: true},
		{name: "drop a direct need", dropB: true},
		{name: "drop a transitive need", transitive: true, dropB: true},
		{name: "drop a transitive need while the tester runs", transitive: true, running: true, dropB: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blocks := []dispatch.DocumentBlock{taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer")}
			needs := "a b"
			if tc.transitive {
				blocks = append(blocks, needing(taskBlock("n", "planner"), needs))
				needs = "n"
			}
			c := needing(taskBlock("c", "tester"), needs)
			d := needing(taskBlock("d", "implementer reviewer"), "c")
			if tc.dropB {
				d = needing(d, "c b")
			}
			blocks = append(blocks, c, d)
			w, grant := startAttestationPlan(t, blocks...)
			inputState := record.TaskDone
			if tc.running && !tc.explicit {
				inputState = record.TaskPassed
			}
			if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				p, err := records.Plan(ctx, tx, "LEGION-209", 1)
				if err != nil {
					return err
				}
				move := func(id string, position int, state record.TaskState) error {
					row, ok := p.TaskOf(id)
					if !ok {
						t.Fatalf("version 1 has no task %s", id)
					}
					return records.MoveTask(ctx, tx, row.ID, record.TaskPlace{Kind: record.PlaceStep, Position: position}, state)
				}
				if !tc.dropB {
					for _, id := range []string{"a", "b"} {
						if err := move(id, 2, inputState); err != nil {
							return err
						}
					}
					if tc.transitive {
						if err := move("n", 1, record.TaskDone); err != nil {
							return err
						}
					}
				}
				if tc.running {
					if err := move("c", 1, record.TaskRunning); err != nil {
						return err
					}
				}
				// Restore the schema the running plan had before the attests migration: drop every
				// column it adds, as its way back does, so applying it again adds them all.
				_, err = tx.Exec(ctx, `alter table plan_tasks drop column attests, drop column attests_from_needs,
					drop column attempt_attests, drop column attestation_replay_place;
					delete from schema_version where version = 20261221101726`)
				return err
			}); err != nil {
				t.Fatalf("prepare the running plan for upgrade: %v", err)
			}
			if applied, err := w.h.store.Migrate(t.Context()); err != nil || applied != 1 {
				t.Fatalf("upgrade the running plan: applied %d migrations, want 1: %v", applied, err)
			}
			before := w.storedPlan(t)
			row, ok := before.TaskOf("c")
			wantTargets := []string{"a", "b"}
			if !ok || !before.TaskAttestations || !slices.Equal(row.Attests, wantTargets) || (row.State == record.TaskRunning) != tc.running {
				t.Fatalf("expected a backfilled plan with c running=%t and targets %v, got mode=%t, c=%+v", tc.running, wantTargets, before.TaskAttestations, row)
			}
			if tc.explicit {
				c.Attributes = map[string]string{"steps": "tester", "needs": needs, "attests": ""}
			}
			if tc.dropB {
				if tc.transitive {
					blocks[2] = needing(taskBlock("n", "planner"), "a")
				} else {
					c = needing(taskBlock("c", "tester"), "a")
				}
			}
			d.Text = "Document the integration test results."
			blocks[len(blocks)-2], blocks[len(blocks)-1] = c, d
			w.h.handoffs.givePlan(childDoc, 2, blocks...)
			answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2)
			wantFromNeeds := true
			if answer.Code != http.StatusOK {
				t.Fatalf("register version 2 = %d, want 200: %s", answer.Code, answer.Body)
			} else if tc.explicit {
				wantTargets, wantFromNeeds = []string{}, false
			} else if tc.dropB {
				wantTargets = []string{"a"}
			}
			// The answer exposes the targets the daemon selected, even when the document omits them.
			if answer.Code == http.StatusOK {
				var response PlanRegisterResponse
				decodeInto(t, answer, &response)
				i := slices.IndexFunc(response.Plan.Tasks, func(task RegisteredTask) bool { return task.ID == "c" })
				if i < 0 {
					t.Errorf("register_plan omitted task c: %+v", response.Plan.Tasks)
				} else if targets := response.Plan.Tasks[i].Attests; targets == nil || !slices.Equal(*targets, wantTargets) {
					t.Errorf("register_plan answered c with attests %v, want %v", targets, wantTargets)
				}
			}
			after := w.storedPlan(t)
			row, ok = after.TaskOf("c")
			if !ok || after.Version.Version != 2 || row.Attests == nil || !slices.Equal(row.Attests, wantTargets) {
				t.Fatalf("stored version %d has c attests=%#v, want version 2 with %#v", after.Version.Version, row.Attests, wantTargets)
			}
			if tc.running && !slices.Equal(after.AttestedInputs("c", 1), []string{"a", "b"}) {
				t.Errorf("c's running attempt attests %v, want its original targets [a b]", after.AttestedInputs("c", 1))
			}
			var fromNeeds bool
			if err := w.h.store.Pool().QueryRow(t.Context(), `select attests_from_needs from plan_tasks
				where issue = 'LEGION-209' and generation = 1 and task = 'c'`).Scan(&fromNeeds); err != nil || fromNeeds != wantFromNeeds {
				t.Fatalf("stored c attests_from_needs=%t, want %t: %v", fromNeeds, wantFromNeeds, err)
			}
		})
	}
}

func TestRegisterPlanTakesTextEditWithAttestersReordered(t *testing.T) {
	a := taskBlock("a", "implementer reviewer")
	b := needing(taskBlock("b", "tester"), "a")
	b.Attributes["attests"] = "a"
	c := needing(taskBlock("c", "reviewer"), "a")
	c.Attributes["attests"] = "a"
	d := needing(taskBlock("d", "planner"), "b c")
	w, grant := startAttestationPlan(t, a, b, c, d)
	if row, ok := w.storedPlan(t).TaskOf("a"); !ok || row.State != record.TaskRunning {
		t.Fatalf("a must be running, got %+v", row)
	}
	a.Text = "Build the widget and document how to run it."
	w.h.handoffs.givePlan(childDoc, 2, a, c, b, d)
	if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2); answer.Code != http.StatusOK {
		t.Fatalf("register reordered version = %d, want 200: %s", answer.Code, answer.Body)
	}
	p := w.storedPlan(t)
	if row, ok := p.TaskOf("a"); !ok || p.Version.Version != 2 || row.BlockText != a.Text || row.State != record.TaskRunning {
		t.Fatalf("want version 2 with a still running and text %q, got version %d with a=%+v", a.Text, p.Version.Version, row)
	}
}

func TestRegisterPlanTakesANewTesterAttestingARunningTask(t *testing.T) {
	for _, tc := range []struct {
		name       string
		alsoRetask bool
	}{
		{name: "add a tester"},
		{name: "add a tester and change a waiting tester", alsoRetask: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := taskBlock("a", "implementer reviewer")
			b := needing(taskBlock("b", "tester"), "a")
			c := needing(taskBlock("c", "planner"), "b")
			w, grant := startAttestationPlan(t, a, b, c)
			prior, ok := w.storedPlan(t).TaskOf("a")
			if !ok || prior.State != record.TaskRunning {
				t.Fatalf("a must be running, got %+v", prior)
			}
			if tc.alsoRetask {
				b = needing(taskBlock("b", "tester"), "a")
				b.Attributes["attests"] = "a"
			}
			tester := needing(taskBlock("tester", "tester"), "a")
			tester.Attributes["attests"] = "a"
			nextC := needing(taskBlock("c", "planner"), "b tester")
			w.h.handoffs.givePlan(childDoc, 2, a, b, nextC, tester)
			if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2); answer.Code != http.StatusOK {
				t.Fatalf("register version with a new tester = %d, want 200: %s", answer.Code, answer.Body)
			}
			p := w.storedPlan(t)
			row, ok := p.TaskOf("a")
			if !ok || p.Version.Version != 2 || row.State != record.TaskRunning || row.Place != prior.Place {
				t.Fatalf("want version 2 with a still at its running step, got version %d with a=%+v", p.Version.Version, row)
			}
			if got := p.AttestedInputs("tester", 1); !slices.Equal(got, []string{"a"}) {
				t.Errorf("the new tester attests %v, want [a]", got)
			}
			var want []string
			if tc.alsoRetask {
				want = []string{"a"}
			}
			if got := p.AttestedInputs("b", 1); !slices.Equal(got, want) {
				t.Errorf("the existing tester attests %v, want %v", got, want)
			}
		})
	}
}

func TestRegisterPlanTakesAttestsEditWhenOnlyCriticPrecedesImplementation(t *testing.T) {
	a := taskBlock("a", "implementer reviewer")
	c := needing(taskBlock("c", "planner implementer"), "a")
	c.Attributes["attests"] = "a"
	d := needing(taskBlock("d", "tester"), "c")
	d.Attributes["attests"] = "c"
	critic := dispatch.DocumentBlock{ID: "critic", Type: plan.RoleBlockType,
		Attributes: map[string]string{"type": "review"}, Text: "Review the proposed work."}
	w, grant := startAttestationPlan(t, a, c, d, critic)
	if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		p, err := records.Plan(ctx, tx, "LEGION-209", 1)
		if err != nil {
			return err
		}
		row, ok := p.TaskOf("c")
		if !ok {
			t.Fatal("version 1 has no task c")
		}
		// Give the stored task an early critic from before this release's step-order guard.
		if _, err := tx.Exec(t.Context(), `
			update plan_steps set role = 'critic', type = 'review', agent = 'critic'
			where issue = 'LEGION-209' and generation = 1 and task = 'c' and position = 1`); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, row.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
	historical := needing(taskBlock("c", "critic implementer"), "a")
	historical.Attributes["attests"] = "a"
	w.h.handoffs.givePlan(childDoc, 1, a, historical, d, critic)
	changed := needing(taskBlock("c", "critic planner implementer"), "a")
	changed.Attributes["attests"] = ""
	w.h.handoffs.givePlan(childDoc, 2, a, changed, d, critic)
	assertPlanRefused(t, registerPlan(w.h, grant, "LEGION-209", childDoc, 2),
		PlanReason{Task: "c", Reason: "step 1 of task c names critic before step 3 (implementer), its last implementation step; a test or review there must run again at the final head. This release of Legion does not carry it out yet."})

	c = needing(taskBlock("c", "critic implementer"), "a")
	c.Attributes["attests"] = ""
	w.h.handoffs.givePlan(childDoc, 2, a, c, d, critic)
	if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2); answer.Code != http.StatusOK {
		t.Fatalf("register version 2 = %d, want 200: %s", answer.Code, answer.Body)
	}
	p := w.storedPlan(t)
	row, ok := p.TaskOf("c")
	if !ok || p.Version.Version != 2 || row.State != record.TaskRunning || row.Attests == nil || len(row.Attests) != 0 {
		t.Fatalf("want c still running at version 2 with an explicit empty list, got version %d with c=%+v", p.Version.Version, row)
	}
	if got := p.AttestedInputs("c", 1); !slices.Equal(got, []string{"a"}) {
		t.Errorf("c's current critic attests %v, want the original listed work [a]", got)
	}
}

func startAttestationPlan(t *testing.T, blocks ...dispatch.DocumentBlock) (planWorld, string) {
	t.Helper()
	w := newPlanWorld(t, true)
	w.givesWithSlug()
	// The fake retains the slice as the held document, which version 2 must not edit.
	w.h.handoffs.givePlan(childDoc, 1, slices.Clone(blocks)...)
	grant := w.root.grant(t)
	if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 1); answer.Code != http.StatusOK {
		t.Fatalf("register version 1 = %d, want 200: %s", answer.Code, answer.Body)
	}
	w.firstStep(t)
	return w, grant
}

func TestRegisterPlanTakesAttestsRevisionWhileTesterRuns(t *testing.T) {
	w, grant, blocks := runningAttestationRevision(t)
	w.h.handoffs.givePlan(childDoc, 2, blocks...)
	answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2)
	if answer.Code != http.StatusOK {
		t.Fatalf("register version 2 = %d, want 200: %s", answer.Code, answer.Body)
	}
	p := w.storedPlan(t)
	c, ok := p.TaskOf("c")
	if !ok || p.Version.Version != 2 || c.State != record.TaskRunning ||
		c.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) || !slices.Equal(c.Attests, []string{"b"}) {
		t.Fatalf("want version 2 to keep c running at step 1 and select b, got version %d with c=%+v", p.Version.Version, c)
	}
}

func runningAttestationRevision(t *testing.T) (planWorld, string, []dispatch.DocumentBlock) {
	t.Helper()
	a, b := taskBlock("a", "implementer reviewer"), taskBlock("b", "implementer reviewer")
	c := needing(taskBlock("c", "tester"), "a b")
	c.Attributes["attests"] = "a"
	w, grant := startAttestationPlan(t, a, b, c)
	if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		p, err := records.Plan(ctx, tx, "LEGION-209", 1)
		if err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			input, ok := p.TaskOf(id)
			if !ok {
				t.Fatalf("version 1 has no task %s", id)
			}
			if err := records.MoveTask(ctx, tx, input.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskDone); err != nil {
				return err
			}
			if err := records.SetPassedHead(ctx, tx, input.Issue, input.Generation, id, "head-"+id); err != nil {
				return err
			}
		}
		row, ok := p.TaskOf("c")
		if !ok {
			t.Fatal("version 1 has no task c")
		}
		if err := records.MoveTask(ctx, tx, row.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
			return err
		}
		return records.SetJoinedHeads(ctx, tx, row.Issue, row.Generation, row.Task, "head-c", map[string]string{"a": "head-a", "b": "head-b"})
	}); err != nil {
		t.Fatal(err)
	}
	nextC := needing(taskBlock("c", "tester"), "a b")
	nextC.Attributes["attests"] = "b"
	return w, grant, []dispatch.DocumentBlock{a, b, nextC}
}

func TestAttestsRevisionWaitsForTheNextAttempt(t *testing.T) {
	w, grant, blocks := runningAttestationRevision(t)
	records := record.NewStore()
	beginJoin := func(want int) {
		t.Helper()
		if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			got, err := records.WaitForJoin(ctx, tx, "LEGION-209", 1, "c", time.Now())
			if err != nil {
				return err
			}
			if got != want {
				t.Fatalf("join attempt = %d, want %d", got, want)
			}
			return records.SetStepWait(ctx, tx, "LEGION-209", 1, "c", record.StepWaitNone, nil)
		}); err != nil {
			t.Fatal(err)
		}
	}
	checkTargets := func(attempt int, want []string) {
		t.Helper()
		p := w.storedPlan(t)
		c, ok := p.TaskOf("c")
		if !ok || c.JoinAttempt != attempt {
			t.Fatalf("want c on attempt %d, got c=%+v", attempt, c)
		}
		if got := p.AttestedInputs("c", 1); !slices.Equal(got, want) {
			t.Errorf("completion on attempt %d attests %v, want %v", attempt, got, want)
		}
		if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `select effect from core_effects where core = $1 and subject = 'LEGION-209' order by id`, workflowcore.Name)
			if err != nil {
				return err
			}
			bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
			if err != nil {
				return err
			}
			var kept corerun.Kept[coreworkflow.Effect]
			for _, body := range bodies {
				var effect composed.WorkflowEffect
				if err := json.Unmarshal(body, &effect); err != nil {
					return err
				}
				if effect.Part == composed.PartWorkflow {
					kept.Effects = append(kept.Effects, effect.Workflow)
				}
			}
			state, err := workflowcore.New(records, w.engine).Load(ctx, tx, "LEGION-209", coreworkflow.Event{}, kept)
			if err != nil {
				return err
			}
			i := slices.IndexFunc(state.Tasks, func(task coreworkflow.Task) bool { return task.ID == "c" })
			if i < 0 || !slices.Equal(state.Tasks[i].AttestationTargets, want) {
				t.Errorf("workflow core on attempt %d must attest %v, got tasks %+v", attempt, want, state.Tasks)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	beginJoin(1)
	checkTargets(1, []string{"a"})
	w.h.handoffs.givePlan(childDoc, 2, blocks...)
	if answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2); answer.Code != http.StatusOK {
		t.Fatalf("register version 2 = %d, want 200: %s", answer.Code, answer.Body)
	}
	checkTargets(1, []string{"a"})
	beginJoin(2)
	checkTargets(2, []string{"b"})
}
