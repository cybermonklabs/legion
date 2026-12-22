package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestRegisterPlanKeepsBackfilledAttestsAcrossVersions(t *testing.T) {
	for _, tc := range []struct {
		name       string
		transitive bool
		explicit   bool
		running    bool
	}{
		{name: "omit direct targets", running: true},
		{name: "omit transitive targets", transitive: true, running: true},
		{name: "clear while running", explicit: true, running: true},
		{name: "clear before integration starts", explicit: true},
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
				if tc.running {
					if err := move("c", 1, record.TaskRunning); err != nil {
						return err
					}
				}
				// Restore the schema the running plan had before the attests migration.
				_, err = tx.Exec(ctx, `alter table plan_tasks drop column attests, drop column if exists attests_from_needs;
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
			d.Text = "Document the integration test results."
			blocks[len(blocks)-2], blocks[len(blocks)-1] = c, d
			w.h.handoffs.givePlan(childDoc, 2, blocks...)
			answer := registerPlan(w.h, grant, "LEGION-209", childDoc, 2)
			wantVersion, wantFromNeeds := 2, true
			if tc.explicit && tc.running {
				assertPlanRefused(t, answer, PlanReason{Task: "c", Reason: "task c is running, so a later version can change only its text."})
				wantVersion = 1
			} else if answer.Code != http.StatusOK {
				t.Fatalf("register version 2 = %d, want 200: %s", answer.Code, answer.Body)
			} else if tc.explicit {
				wantTargets, wantFromNeeds = []string{}, false
			}
			// register_plan answers each task's list as the store keeps it, so a block that omits
			// attests is answered with the filled list it carries, not with none.
			if answer.Code == http.StatusOK {
				var response PlanRegisterResponse
				decodeInto(t, answer, &response)
				i := slices.IndexFunc(response.Plan.Tasks, func(task RegisteredTask) bool { return task.ID == "c" })
				if i < 0 || response.Plan.Tasks[i].Attests == nil || !slices.Equal(*response.Plan.Tasks[i].Attests, wantTargets) {
					t.Fatalf("register_plan answered c with attests %+v, want %#v", response.Plan.Tasks, wantTargets)
				}
			}
			after := w.storedPlan(t)
			row, ok = after.TaskOf("c")
			if !ok || after.Version.Version != wantVersion || row.Attests == nil || !slices.Equal(row.Attests, wantTargets) {
				t.Fatalf("stored version %d has c attests=%#v, want version %d with %#v", after.Version.Version, row.Attests, wantVersion, wantTargets)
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
