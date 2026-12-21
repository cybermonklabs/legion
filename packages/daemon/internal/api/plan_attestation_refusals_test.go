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
	type check struct {
		steps, needs string
		roleType     plan.Type
	}
	for _, tc := range []struct {
		name, refusedStep string
		old, next         check
		state             record.TaskState
	}{
		{"new task attests done work", "tester", check{}, check{steps: "tester"}, record.TaskDone},
		{"new step of existing task attests done work", "reviewer", check{steps: "tester"}, check{steps: "tester reviewer"}, record.TaskDone},
		{"existing attester moves after a planner", "", check{steps: "tester"}, check{steps: "planner tester"}, record.TaskDone},
		{"new attester of work that passed but is not done", "", check{}, check{steps: "tester"}, record.TaskPassed},
		{"existing tester gains a done input", "tester", check{steps: "tester", needs: "b"}, check{steps: "tester", needs: "a b"}, record.TaskDone},
		{"a changed need gives two steps a done input", "tester reviewer", check{steps: "tester", needs: "b"}, check{steps: "tester reviewer", needs: "a b"}, record.TaskDone},
		{"existing role changes to testing", "prober", check{steps: "prober", roleType: plan.TypeDesign}, check{steps: "prober", roleType: plan.TypeTesting}, record.TaskDone},
		{"existing tester loses its implementation step", "tester", check{steps: "implementer tester"}, check{steps: "tester"}, record.TaskDone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			blocks := func(line check) []dispatch.DocumentBlock {
				out := []dispatch.DocumentBlock{taskBlock("a", "implementer reviewer")}
				finish := taskBlock("finish", "implementer reviewer acceptance:owner")
				if line.steps == "" {
					return append(out, needing(finish, childRef("a")))
				}
				if line.roleType != "" {
					out = append(out, dispatch.DocumentBlock{ID: "prober", Type: plan.RoleBlockType,
						Attributes: map[string]string{"type": string(line.roleType)}, Text: "Check the work."})
				}
				var needs []string
				if line.needs == "" {
					line.needs = "a"
				}
				for _, id := range strings.Fields(line.needs) {
					if id == "b" {
						out = append(out, taskBlock("b", "implementer reviewer"))
					}
					needs = append(needs, childRef(id))
				}
				return append(out, needing(taskBlock("check", line.steps), strings.Join(needs, " ")),
					needing(finish, childRef("check")+" "+childRef("a")))
			}
			w.h.handoffs.givePlan(childDoc, 1, blocks(tc.old)...)
			w.registeredAdded(t, w.root, 1)
			w.h.handoffs.givePlan(childDoc, 2, blocks(tc.next)...)
			records := record.NewStore()
			if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := records.MarkRunStarted(ctx, tx, "LEGION-209", 1, "LEGION-208", time.Now(), true); err != nil {
					return err
				}
				if err := records.SetPassedHead(ctx, tx, "LEGION-209", 1, "a", "head-a"); err != nil {
					return err
				}
				held, err := records.Plan(ctx, tx, "LEGION-209", 1)
				if err != nil {
					return err
				}
				if !held.TaskAttestations {
					t.Fatal("the run must allow a dependent start after its input passes")
				}
				a, _ := held.TaskOf("a")
				return records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, tc.state)
			}); err != nil {
				t.Fatalf("set the state of task a: %v", err)
			}
			queuedStarts := func() (total, check int) {
				t.Helper()
				if err := w.h.store.Pool().QueryRow(t.Context(),
					`select count(*), count(*) filter (where payload->>'task' = 'check') from outbox
					where issue = 'LEGION-209'
					and (kind = 'task_branch' or (kind = 'supervise' and payload->>'op' = 'start'))`).Scan(&total, &check); err != nil {
					t.Fatalf("count queued starts: %v", err)
				}
				return total, check
			}
			if tc.refusedStep == "" {
				w.registeredAdded(t, w.root, 2)
				if tc.state == record.TaskPassed {
					if _, starts := queuedStarts(); starts == 0 {
						t.Error("queued starts of check = 0, want a start for the newly added attester")
					}
				}
				return
			}
			before := w.tasksOf(t, 1)
			var expected [][]string
			for _, step := range strings.Fields(tc.refusedStep) {
				expected = append(expected, []string{step, "task a", "done"})
			}
			assertAttestationReasons(t, w, 2, "check", expected...)
			if got := w.versionsOf(t, 1); len(got) != 1 || got[0].Version != 1 {
				t.Errorf("recorded versions = %+v, want only version 1", got)
			}
			if got := w.tasksOf(t, 1); !slices.Equal(got, before) {
				t.Errorf("recorded tasks = %v, want unchanged %v", got, before)
			}
			if starts, _ := queuedStarts(); starts != 0 {
				t.Errorf("queued starts = %d, want none", starts)
			}
		})
	}
}

func TestRegisterPlanJudgesSharedKeysAgainstTaskState(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	const old = "implementer:maker tester:maker reviewer"
	const fixed = "implementer:maker tester:reader reviewer"
	for _, tc := range []struct {
		name, steps string
		state       record.TaskState
		version     int
		refuse      bool
	}{
		{"waiting shared key is refused", old, record.TaskWaiting, 2, true},
		{"waiting shared key is corrected", fixed, record.TaskWaiting, 2, false},
		{"running shared key is carried", old, record.TaskRunning, 2, false},
		{"done shared key is carried", old, record.TaskDone, 2, false},
		{"current version is given again", old, record.TaskRunning, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			blocks := func(steps string) []dispatch.DocumentBlock {
				return []dispatch.DocumentBlock{taskBlock("a", steps),
					needing(taskBlock("finish", "implementer reviewer"), childRef("a"))}
			}
			w.h.handoffs.givePlan(childDoc, 1, blocks(old)...)
			if tc.version > 1 {
				w.h.handoffs.givePlan(childDoc, tc.version, blocks(tc.steps)...)
			}
			records := record.NewStore()
			if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				v := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: childDoc,
					Source: record.PlanSourceOwner, GivenBy: w.root.token, GivenAt: time.Now()}
				tasks := []record.PlanTask{
					{Issue: issue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do the change.", State: record.TaskWaiting},
					{Issue: issue, Generation: 1, Task: "finish", PlanVersion: 1, BlockText: "Do the change.", Needs: []string{"a"}, State: record.TaskWaiting},
				}
				steps := []record.PlanStep{
					{Issue: issue, Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "maker", Type: plan.TypeImplementation, Agent: "implementer"},
					{Issue: issue, Generation: 1, Task: "a", Position: 2, Role: "tester", AgentKey: "maker", Type: plan.TypeTesting, Agent: "implementer"},
					{Issue: issue, Generation: 1, Task: "a", Position: 3, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
					{Issue: issue, Generation: 1, Task: "finish", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
					{Issue: issue, Generation: 1, Task: "finish", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
				}
				if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
					return err
				}
				if tc.state == record.TaskWaiting {
					return nil
				}
				held, err := records.Plan(ctx, tx, issue, 1)
				if err != nil {
					return err
				}
				a, _ := held.TaskOf("a")
				position := 1
				if tc.state == record.TaskDone {
					position = 3
				}
				return records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: position}, tc.state)
			}); err != nil {
				t.Fatalf("seed plan in force: %v", err)
			}
			if tc.refuse {
				assertAttestationRefusal(t, w, tc.version, "a", "tester:maker", "Use a different key or leave the key empty")
				return
			}
			w.registeredAdded(t, w.root, tc.version)
		})
	}
}

func TestRegisterPlanChecksCarriedAttestersOfChangedWork(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	type line struct{ steps, needs, attests string }
	reworked := line{steps: "implementer reviewer"}
	routed := line{steps: "planner", needs: "a"}
	for _, tc := range []struct {
		name, aSteps string
		aState       record.TaskState
		m            [2]line // task m in versions 1 and 2
		check        line
		// stored: version 1 predates the key refusal, so the test stores it without registering it.
		stored bool
		want   []string // nil when version 2 is taken
	}{
		{"implementation takes the carried tester's key", "implementer reviewer", record.TaskDone,
			[2]line{reworked, {steps: "implementer:k reviewer"}}, line{steps: "tester:k", needs: "m"}, false,
			[]string{"tester:k", "task m", "Use a different key on the implementation step"}},
		{"changed needs route the carried tester to done work", "implementer reviewer", record.TaskDone,
			[2]line{reworked, routed}, line{steps: "tester", needs: "m"}, false, []string{"tester", "task a", "done"}},
		{"changed needs route the carried tester to a carried implementation of its key", "implementer:k reviewer", record.TaskPassed,
			[2]line{reworked, routed}, line{steps: "tester:k", needs: "m"}, false, []string{"tester:k", "task a", "cannot change either step"}},
		{"a carried tester keeps the key it shared in the plan in force", "implementer:k reviewer", record.TaskPassed,
			[2]line{routed, routed}, line{steps: "tester:k", needs: "m"}, true, nil},
		{"an unselected input takes the carried tester's key", "implementer reviewer", record.TaskPassed,
			[2]line{reworked, {steps: "implementer:k reviewer"}}, line{steps: "tester:k", needs: "a m", attests: "a"}, false, nil},
		{"an implicitly attested input takes the carried tester's key", "implementer reviewer", record.TaskPassed,
			[2]line{reworked, {steps: "implementer:k reviewer"}}, line{steps: "tester:k", needs: "a m"}, false,
			[]string{"tester:k", "task m", "Use a different key on the implementation step"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newPlanWorld(t, true)
			w.givesWithSlug()
			block := func(id string, spec line) dispatch.DocumentBlock {
				b := taskBlock(id, spec.steps)
				needs := strings.Fields(spec.needs)
				for i, need := range needs {
					needs[i] = childRef(need)
				}
				if len(needs) != 0 {
					b = needing(b, strings.Join(needs, " "))
				}
				if spec.attests != "" {
					b.Attributes["attests"] = spec.attests
				}
				return b
			}
			blocks := func(m line) []dispatch.DocumentBlock {
				return []dispatch.DocumentBlock{
					taskBlock("a", tc.aSteps), block("m", m), block("check", tc.check),
					needing(taskBlock("finish", "implementer reviewer acceptance:owner"), childRef("check")+" "+childRef("a")),
				}
			}
			w.h.handoffs.givePlan(childDoc, 1, blocks(tc.m[0])...)
			records := record.NewStore()
			if tc.stored {
				if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					return records.PutPlan(ctx, tx, record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: childDoc,
						Source: record.PlanSourceOwner, GivenBy: w.root.token, GivenAt: time.Now()},
						[]record.PlanTask{
							{Issue: issue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do the change.", State: record.TaskWaiting},
							{Issue: issue, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Do the change.", Needs: []string{"a"}, State: record.TaskWaiting},
							{Issue: issue, Generation: 1, Task: "check", PlanVersion: 1, BlockText: "Do the change.", Needs: []string{"m"}, State: record.TaskWaiting},
							{Issue: issue, Generation: 1, Task: "finish", PlanVersion: 1, BlockText: "Do the change.", Needs: []string{"check", "a"}, State: record.TaskWaiting},
						},
						[]record.PlanStep{
							{Issue: issue, Generation: 1, Task: "a", Position: 1, Role: "implementer", AgentKey: "k", Type: plan.TypeImplementation, Agent: "implementer"},
							{Issue: issue, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
							{Issue: issue, Generation: 1, Task: "m", Position: 1, Role: "planner", Type: plan.TypePlanning, Agent: "planner"},
							{Issue: issue, Generation: 1, Task: "check", Position: 1, Role: "tester", AgentKey: "k", Type: plan.TypeTesting, Agent: "implementer"},
							{Issue: issue, Generation: 1, Task: "finish", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
							{Issue: issue, Generation: 1, Task: "finish", Position: 2, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
							{Issue: issue, Generation: 1, Task: "finish", Position: 3, Role: "acceptance", AgentKey: "owner", Type: plan.TypeReview},
						})
				}); err != nil {
					t.Fatalf("store version 1: %v", err)
				}
			} else {
				w.registeredAdded(t, w.root, 1)
			}
			w.h.handoffs.givePlan(childDoc, 2, blocks(tc.m[1])...)
			if err := store.Transact(t.Context(), w.h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				if err := records.MarkRunStarted(ctx, tx, issue, 1, "LEGION-208", time.Now(), true); err != nil {
					return err
				}
				held, err := records.Plan(ctx, tx, issue, 1)
				if err != nil {
					return err
				}
				a, _ := held.TaskOf("a")
				m, _ := held.TaskOf("m")
				check, _ := held.TaskOf("check")
				if err := records.MoveTask(ctx, tx, a.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, tc.aState); err != nil {
					return err
				}
				mLast := record.TaskPlace{Kind: record.PlaceStep, Position: len(strings.Fields(tc.m[0].steps))}
				if err := records.MoveTask(ctx, tx, m.ID, mLast, record.TaskPassed); err != nil {
					return err
				}
				if err := records.MoveTask(ctx, tx, check.ID, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
					return err
				}
				return records.StopTask(ctx, tx, m.ID, "the owner stopped m to rework it")
			}); err != nil {
				t.Fatalf("seed the task states: %v", err)
			}
			if tc.want == nil {
				w.registeredAdded(t, w.root, 2)
				return
			}
			assertAttestationRefusal(t, w, 2, "check", tc.want...)
			if got := w.versionsOf(t, 1); len(got) != 1 || got[0].Version != 1 {
				t.Errorf("recorded versions = %+v, want only version 1", got)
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
	assertAttestationReasons(t, w, version, task, words)
}

func assertAttestationReasons(t *testing.T, w planWorld, version int, task string, expected ...[]string) {
	t.Helper()
	answer := registerPlan(w.h, w.root.grant(t), "LEGION-209", childDoc, version)
	if answer.Code != http.StatusConflict {
		t.Fatalf("register version %d = %d %s, want 409 PLAN_REFUSED", version, answer.Code, answer.Body)
	}
	var refusal PlanRefusal
	decodeInto(t, answer, &refusal)
	if refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != len(expected) {
		t.Fatalf("refusal = %+v, want %d reasons for task %s", refusal, len(expected), task)
	}
	for i, reason := range refusal.Reasons {
		if reason.Task != task {
			t.Errorf("refusal names task %q, want %q", reason.Task, task)
		}
		for _, word := range expected[i] {
			if !strings.Contains(reason.Reason, word) {
				t.Errorf("refusal = %q, want it to name %q", reason.Reason, word)
			}
		}
	}
}
