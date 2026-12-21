package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestRegisterPlanRefusesAnAttesterWithTheImplementersKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, work, check, task, step string
	}{
		{"same task", "implementer:maker tester:maker reviewer acceptance:owner", "", "a", "tester:maker"},
		{"integration task", "implementer:maker reviewer", "tester:maker acceptance:owner", "check", "tester:maker"},
		{"different key", "implementer:maker tester:reader reviewer acceptance:owner", "", "", ""},
		{"reuse on unrelated work", "implementer:maker reviewer", "implementer:other tester:maker acceptance:owner", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			blocks := []dispatch.DocumentBlock{taskBlock("a", tc.work)}
			if tc.check != "" {
				blocks = append(blocks, needing(taskBlock("check", tc.check), childRef("a")))
			}
			w.h.handoffs.givePlan(childDoc, 1, blocks...)
			if tc.task == "" {
				if got := w.registeredAdded(t, w.root, 1); len(got) != len(blocks) {
					t.Fatalf("registered tasks = %v, want all %d tasks", got, len(blocks))
				}
				return
			}
			assertAttestationRefusal(t, w, 1, tc.task, tc.step, "task a", "key", "maker")
			if got := w.versionsOf(t, 1); len(got) != 0 {
				t.Errorf("recorded versions = %+v, want none", got)
			}
		})
	}
}

func TestRegisterPlanRefusesANewAttesterOfDoneWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, oldCheck, newCheck, refusedStep string
		state                                 record.TaskState
	}{
		{"new task attests done work", "", "tester", "tester", record.TaskDone},
		{"new step of existing task attests done work", "tester", "tester reviewer", "reviewer", record.TaskDone},
		{"existing attester moves after a planner", "tester", "planner tester", "", record.TaskDone},
		{"new attester of work that passed but is not done", "", "tester", "", record.TaskPassed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			blocks := func(check string) []dispatch.DocumentBlock {
				a := taskBlock("a", "implementer reviewer")
				finish := taskBlock("finish", "implementer reviewer acceptance:owner")
				if check == "" {
					return []dispatch.DocumentBlock{a, needing(finish, childRef("a"))}
				}
				return []dispatch.DocumentBlock{a, needing(taskBlock("check", check), childRef("a")), needing(finish, childRef("check"))}
			}
			w.h.handoffs.givePlan(childDoc, 1, blocks(tc.oldCheck)...)
			w.registeredAdded(t, w.root, 1)
			w.h.handoffs.givePlan(childDoc, 2, blocks(tc.newCheck)...)
			records := record.NewStore()
			if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				held, err := records.Plan(ctx, tx, "LEGION-209", 1)
				if err != nil {
					return err
				}
				a, _ := held.TaskOf("a")
				return records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, tc.state)
			}); err != nil {
				t.Fatalf("set the state of task a: %v", err)
			}
			if tc.refusedStep == "" {
				w.registeredAdded(t, w.root, 2)
				return
			}
			before := w.tasksOf(t, 1)
			assertAttestationRefusal(t, w, 2, "check", tc.refusedStep, "task a", "done")
			if got := w.versionsOf(t, 1); len(got) != 1 || got[0].Version != 1 {
				t.Errorf("recorded versions = %+v, want only version 1", got)
			}
			if got := w.tasksOf(t, 1); !slices.Equal(got, before) {
				t.Errorf("recorded tasks = %v, want unchanged %v", got, before)
			}
			var starts int
			if err := w.h.store.Pool().QueryRow(t.Context(), `select count(*) from outbox
				where issue = 'LEGION-209' and kind = 'supervise' and payload->>'op' = 'start'`).Scan(&starts); err != nil || starts != 0 {
				t.Errorf("queued starts = %d (%v), want none", starts, err)
			}
		})
	}
}

func TestRegisterPlanExemptsOnlyGeneratedOwnerAloneSteps(t *testing.T) {
	t.Parallel()
	for _, source := range []string{record.PlanSourceOwner, record.PlanSourceDefault} {
		t.Run(source, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			const issue = "LEGION-209"
			const words = "implementer:maker tester:maker reviewer acceptance:owner"
			records := record.NewStore()
			now := time.Now()
			if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if _, err := records.PutAssignments(ctx, tx, issue, []record.Assignment{{
					Experiment: "planning", Unit: "issue", Variant: "third", Mode: "on", DrawnAt: &now, Plan: string(config.PlanGroupOwnerAlone),
				}}); err != nil {
					return err
				}
				if source == record.PlanSourceOwner {
					return nil
				}
				v := record.PlanVersion{Issue: issue, Generation: 1, Source: source, GivenAt: now}
				task := record.PlanTask{Issue: issue, Generation: 1, Task: "default", BlockText: "Old text.", StepsByDefault: true, State: record.TaskWaiting}
				steps := []record.PlanStep{
					{Issue: issue, Generation: 1, Task: "default", Position: 1, Role: "implementer", AgentKey: "maker", Type: plan.TypeImplementation, Agent: "maker"},
					{Issue: issue, Generation: 1, Task: "default", Position: 2, Role: "tester", AgentKey: "maker", Type: plan.TypeTesting, Agent: "maker"},
					{Issue: issue, Generation: 1, Task: "default", Position: 3, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
					{Issue: issue, Generation: 1, Task: "default", Position: 4, Role: "acceptance", AgentKey: "owner", Type: plan.TypeReview},
				}
				if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
					return err
				}
				held, err := records.Plan(ctx, tx, issue, 1)
				if err != nil {
					return err
				}
				current, _ := held.TaskOf("default")
				return records.MoveTask(ctx, tx, current.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
			}); err != nil {
				t.Fatalf("record the experiment draw and its plan: %v", err)
			}
			if source == record.PlanSourceOwner {
				w.h.handoffs.givePlan(childDoc, 1, taskBlock("default", words))
				assertAttestationRefusal(t, w, 1, "default", "tester:maker", "key")
				return
			}
			w.h.handoffs.givePlan(childDoc, 1, taskBlock("default", ""))
			w.registeredAdded(t, w.root, 1)
			got, err := store.ReadOnly(t.Context(), w.h.store.Pool(), "read the plan after changing its text",
				func(ctx context.Context, tx pgx.Tx) (*record.StoredPlan, error) {
					return records.Plan(ctx, tx, issue, 1)
				})
			if err != nil || got == nil || got.Version.Source != record.PlanSourceDefault ||
				!slices.Equal(plan.Words(record.NamedSteps(got.Steps["default"])), strings.Fields(words)) {
				t.Fatalf("plan after changing its text = %+v, %v; want the generated steps and source kept", got, err)
			}
		})
	}
}

func assertAttestationRefusal(t *testing.T, w planWorld, version int, task string, words ...string) {
	t.Helper()
	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, version)
	if answer.Code != http.StatusConflict {
		t.Fatalf("register version %d = %d %s, want 409 PLAN_REFUSED", version, answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 || refusal.Reasons[0].Task != task {
		t.Fatalf("refusal = %+v, want PLAN_REFUSED naming only task %s", refusal, task)
	}
	for _, word := range words {
		if !strings.Contains(refusal.Reasons[0].Reason, word) {
			t.Errorf("refusal = %q, want it to name %q", refusal.Reasons[0].Reason, word)
		}
	}
}
