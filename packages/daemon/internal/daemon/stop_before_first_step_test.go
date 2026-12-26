package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAStopBeforeAReadmittedIssuesFirstStepSettlesItsPlan(t *testing.T) {
	t.Parallel()
	t.Run("architect stops the selected Dispatch task before launch", stopSelectedTaskBeforeLaunch)
	for _, tc := range []struct {
		name        string
		generation  uint64
		task        string
		stopTask    string
		refusedTask string
		currentPlan bool
		readyClaim  bool
		todo        bool
		neverMerged bool
	}{
		{name: "a next change refuses the last run's task and stops default", generation: 2, task: "document", stopTask: planmodel.DefaultTask, refusedTask: "document"},
		{name: "a next change stops the task its own plan gives", generation: 2, task: "document", stopTask: "document", refusedTask: "", currentPlan: true},
		{name: "a person's todo on merged work opens a next change that refuses the last run's task and stops default", generation: 2, task: "document", stopTask: planmodel.DefaultTask, refusedTask: "document", todo: true},
		{name: "a person's todo on work confirmed never merged takes the owner's last plan from its start", generation: 2, task: "document", stopTask: "document", refusedTask: planmodel.DefaultTask, todo: true, neverMerged: true},
		{name: "generation 3 with a ready implementer refuses obsolete a and stops default", generation: 3, task: "a", stopTask: planmodel.DefaultTask, refusedTask: "a", readyClaim: true},
		{name: "generation 3 with a ready implementer stops its own registered a", generation: 3, task: "a", stopTask: "a", refusedTask: planmodel.DefaultTask, currentPlan: true, readyClaim: true},
		{name: "generation 3 with a ready implementer takes a person's todo on merged work and stops default", generation: 3, task: "a", stopTask: planmodel.DefaultTask, refusedTask: "a", readyClaim: true, todo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool, cfg, o, rt := startedAgainDaemon(t)
			cfg.AdmissionCap = 1
			cfg.Gates = config.Gates{Design: config.DesignGateRootIssues.Steps()}
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			key, other := cfg.Project+"-1", cfg.Project+"-2"
			owner, err := claim.NewToken(project, key, claim.RoleArchitect)
			if err != nil {
				t.Fatal(err)
			}
			records := record.NewStore()
			engine := startedAgainEngine(cfg)
			admission := admit.New(records, engine, cfg.AdmissionCap, cfg.Project, quietLogger())
			var kept supervise.Claim
			if tc.readyClaim {
				implementer, err := claim.NewToken(project, key, claim.RoleImplementer)
				if err != nil {
					t.Fatal(err)
				}
				kept = stoppableWorker(cfg, project, implementer, key, key, claim.RoleImplementer, phase.Implementing)
				kept.State, kept.Pending, kept.ServingGeneration = supervise.StateReady, nil, 1
				seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, key, key, phase.Admitted), kept)
				kept = storedClaim(t, cfg, implementer)
			} else {
				seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, key, key, phase.Admitted))
			}
			given := intake.PlanGiven{Issue: key, Generation: 1, GivenBy: owner,
				Plan: planmodel.Plan{ArtifactID: "plan-artifact", Version: 1, Tasks: []planmodel.Task{{ID: tc.task, Text: "Document the widget.",
					Steps: []planmodel.Step{{Role: "implementer"}, {Role: "reviewer"}}}}}}
			applyFact(t, pool, "api", "old-plan:"+key, given, engine)
			readmit := func(generation uint64) {
				t.Helper()
				lingerTree(t, pool, records, key)
				if tc.neverMerged {
					confirmOutboxNeverMerged(t, pool, key)
				}
				applyFact(t, pool, "dispatch", fmt.Sprintf("todo-again:%s:%d", key, generation),
					intake.DispatchIssue{Key: key, ResolvedRepo: startedAgainRepo, Seq: int64(4 + generation),
						Type: "issue.updated", Status: "todo", Title: key, Rank: key, HandedOver: true}, engine, admission)
				if issue := readIssue(t, pool, key); issue.Generation != generation || issue.Phase != phase.Admitted || issue.Hold != nil || record.OnNextChange(*issue) == tc.neverMerged {
					t.Fatalf("the todo's run = %+v, want generation %d admitted with no hold, its next change open unless the work never merged (%t)", issue, generation, tc.neverMerged)
				}
			}
			standAtMerge := func(generation uint64) {
				t.Helper()
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.PutGate(ctx, tx, openSpecGate(key, int(generation)))
				}); err != nil {
					t.Fatalf("open the spec gate of %s at generation %d: %v", key, generation, err)
				}
				if err := store.Transact(pg.InClass(engine.OpenFact(ctx), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := testpg.TakeExclusive(ctx, tx); err != nil {
						return err
					}
					issue, err := records.Issue(ctx, tx, key)
					if err != nil {
						return err
					}
					if err := engine.StartFirstPhase(ctx, tx, *issue, nil); err != nil {
						return err
					}
					return engine.SettleFact(ctx, tx)
				}); err != nil {
					t.Fatalf("start the earlier run of %s at generation %d: %v", key, generation, err)
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					task := storedTaskID(t, tx, records, key, generation, tc.task)
					return records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
				}); err != nil {
					t.Fatalf("stand the earlier task at its merge: %v", err)
				}
			}
			mergeRun := func(generation uint64) {
				t.Helper()
				standAtMerge(generation)
				mergingPhase(t, pool, key)
				seedMergeablePullRequest(t, pool, key)
				applyFact(t, pool, "api", fmt.Sprintf("old-merge:%s:%d", key, generation),
					intake.PullRequestMerged{Repo: startedAgainRepo, Number: 42, HeadSHA: "head", Base: "main",
						MergeSHA: "0bada55e0bada55e0bada55e0bada55e0bada55e", MergedAt: time.Now()}, engine, admission)
				if issue := readIssue(t, pool, key); issue.Generation != generation || issue.Phase != phase.Verifying || issue.Merge.Number != 42 {
					t.Fatalf("the earlier run after its merge = %+v, want generation %d verifying at merge 42", issue, generation)
				}
				if held := slotHolders(t, pool); len(held) != 0 {
					t.Fatalf("the admission slots are held by %v after %s merged, want none", held, key)
				}
			}
			for generation := uint64(1); generation < tc.generation; generation++ {
				if generation > 1 {
					approved := int(generation - 1)
					if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
						return records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "artifact-" + key,
							LatestVersion: int(generation), ApprovedVersion: &approved})
					}); err != nil {
						t.Fatalf("put the design of %s's change %d awaiting approval: %v", key, generation, err)
					}
					readmit(generation)
					given.Generation = generation
					applyFact(t, pool, "api", fmt.Sprintf("change-plan:%s:%d", key, generation), given, engine)
					if held := slotHolders(t, pool); !reflect.DeepEqual(held, []string{key}) {
						t.Fatalf("the intermediate run's slot holders = %v, want only %s before its first step", held, key)
					}
				}
				if tc.neverMerged {
					standAtMerge(generation)
				} else {
					mergeRun(generation)
				}
			}
			seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, other, other, phase.Admitted))
			readPlan := func(generation uint64) *record.StoredPlan {
				t.Helper()
				var stored *record.StoredPlan
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					stored, err = records.Plan(ctx, tx, key, generation)
					return err
				}); err != nil {
					t.Fatalf("read the plan of %s at generation %d: %v", key, generation, err)
				}
				return stored
			}
			previous := make(map[uint64]*record.StoredPlan)
			earlierState := record.TaskDone
			if tc.neverMerged {
				earlierState = record.TaskRunning
			}
			for generation := uint64(1); generation < tc.generation; generation++ {
				if stored := readPlan(generation); stored == nil || len(stored.Tasks) != 1 || stored.Tasks[0].Task != tc.task || stored.Tasks[0].State != earlierState {
					t.Fatalf("the earlier run's plan at generation %d = %+v, want its %s task %s", generation, stored, tc.task, earlierState)
				}
			}
			if !tc.todo {
				if err := store.Transact(pg.InClass(engine.OpenFact(ctx), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := testpg.TakeExclusive(ctx, tx); err != nil {
						return err
					}
					issue, err := records.Issue(ctx, tx, key)
					if err != nil {
						return err
					}
					if _, err := engine.StartNextChange(ctx, tx, *issue, nil, workflow.ChangeInPlace(*issue)); err != nil {
						return err
					}
					return engine.SettleFact(ctx, tx)
				}); err != nil {
					t.Fatalf("open the next change of %s: %v", key, err)
				}
			} else {
				readmit(tc.generation)
			}
			for generation := uint64(1); generation < tc.generation; generation++ {
				previous[generation] = readPlan(generation)
			}
			if current := readPlan(tc.generation); current != nil {
				t.Fatalf("generation %d already holds %+v before its first step, want no plan rows yet", tc.generation, current)
			}
			if tc.currentPlan {
				given.Generation, given.Plan.Version = tc.generation, 2
				given.Plan.Tasks[0].Text = "Document the revised widget."
				applyFact(t, pool, "api", "current-plan:"+key, given, engine)
			}

			applies := make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
			var supervising *supervisor
			o.supervising = func(s *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
				supervising = s
				applies <- apply
			}
			d := startDaemon(t, cfg, o)
			apply := testwait.Receive(t, "the booted daemon's fact apply callback", applies)
			passed(t, pool, "before the unstarted task stops")
			before := readIssue(t, pool, key)
			if before.Generation != tc.generation || before.Phase != phase.Admitted || before.Hold != nil || record.OnNextChange(*before) == tc.neverMerged {
				t.Fatalf("before the stop %s = %+v, want generation %d admitted before its first step (next change unless the work never merged, %t)", key, before, tc.generation, tc.neverMerged)
			}
			if held := slotHolders(t, pool); !reflect.DeepEqual(held, []string{other}) {
				t.Fatalf("before the stop the slot holders = %v, want only %s, not %s", held, other, key)
			}
			assertKept := func(when string) {
				t.Helper()
				if !tc.readyClaim {
					return
				}
				machine, ok := supervising.Machine(kept.Token)
				if !ok {
					t.Fatalf("%s the supervisor holds no retained implementer %s", when, kept.Token)
				}
				for where, held := range map[string]supervise.Claim{"store": storedClaim(t, cfg, kept.Token), "supervisor": machine.Claim()} {
					if held.State != supervise.StateReady || held.Generation != kept.Generation || held.Pending != nil ||
						held.ServingGeneration != kept.ServingGeneration || held.Session != kept.Session || held.SessionFile != kept.SessionFile ||
						held.Tree != kept.Tree || held.Budgets != kept.Budgets || !reflect.DeepEqual(held.Locator, kept.Locator) {
						t.Fatalf("%s the %s holds implementer %+v, want the earlier ready claim and session unchanged: %+v", when, where, held, kept)
					}
				}
			}
			assertEarlierPlans := func(when string) {
				t.Helper()
				for generation, stored := range previous {
					if after := readPlan(generation); !reflect.DeepEqual(after, stored) {
						t.Fatalf("%s changed generation %d's plan:\n before %+v\n after  %+v", when, generation, stored, after)
					}
				}
			}
			assertKept("before the stop")
			beforePlan := readPlan(tc.generation)
			var newest *record.StoredPlan
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				newest, err = record.OwnersNewestPlan(ctx, records, tx, *before)
				return err
			}); err != nil {
				t.Fatalf("read the owner's newest plan before the stop: %v", err)
			}
			if newest == nil || len(newest.Tasks) != 1 || newest.Tasks[0].Task != tc.task {
				t.Fatalf("the newest owner plan = %+v, current plan %+v; want one task %s in the owner's plan", newest, beforePlan, tc.task)
			}
			if (beforePlan != nil) != tc.currentPlan {
				t.Fatalf("the current plan = %+v, newest owner plan %+v; want current plan present %t", beforePlan, newest, tc.currentPlan)
			}
			if beforePlan != nil && (len(beforePlan.Tasks) != 1 || beforePlan.Tasks[0].Task != tc.stopTask ||
				beforePlan.Tasks[0].State != record.TaskWaiting || beforePlan.Tasks[0].Place != (record.TaskPlace{})) {
				t.Fatalf("before the stop the current plan = %+v, want one task %s waiting at no act", beforePlan, tc.stopTask)
			}
			t.Logf("premise: generation %d admitted, no hold or slot, next change %t; current plan %+v; newest owner plan %+v; expected stop task %s; retained claim %s",
				before.Generation, record.OnNextChange(*before), beforePlan, newest, tc.stopTask, kept.Token)
			stop := intake.TaskStopped{Issue: key, Task: tc.stopTask, By: owner, Generation: tc.generation}
			if tc.refusedTask != "" {
				missing := stop
				missing.Task = tc.refusedTask
				result, err := apply(ctx, "api", "stop-absent-task:"+key, missing)
				if err != nil {
					t.Fatalf("stop absent task %s before generation %d's first step: underlying apply error: %v (refusal %+v)",
						missing.Task, tc.generation, err, result.Refusal)
				}
				if want := intake.TaskNotFound(key, missing.Task, []string{tc.stopTask}); !reflect.DeepEqual(result.Refusal, want) {
					t.Fatalf("the stop of absent task %s = %+v, want %+v", missing.Task, result.Refusal, want)
				}
				after := readIssue(t, pool, key)
				if after.Generation != tc.generation || after.Phase != phase.Admitted || after.Hold != nil || after.NextChange != before.NextChange || after.Status != before.Status {
					t.Fatalf("the refused stop changed the issue:\n before %+v\n after  %+v", before, after)
				}
				if afterPlan := readPlan(tc.generation); !reflect.DeepEqual(afterPlan, beforePlan) {
					t.Fatalf("the refused stop changed generation %d's plan:\n before %+v\n after  %+v", tc.generation, beforePlan, afterPlan)
				}
				if held := slotHolders(t, pool); !reflect.DeepEqual(held, []string{other}) {
					t.Fatalf("the refused stop changed the slot holders to %v, want only %s", held, other)
				}
				assertEarlierPlans("the refused stop")
				assertKept("after the refused stop")
			}
			result, err := apply(ctx, "api", "stop-current-task:"+key, stop)
			if err != nil || result.Refusal != nil {
				t.Fatalf("stop task %s of generation %d = %+v, underlying apply error: %v; want it taken", stop.Task, tc.generation, result.Refusal, err)
			}
			finish(t, pool, records, other)
			passed(t, pool, "after freeing the admission slot")
			issue := d.state().Issues[key]
			if issue.Generation != tc.generation || issue.Phase != phase.Held || issue.HeldFrom != string(phase.Admitted) || issue.HoldReason != string(record.HoldTaskStopped) {
				t.Fatalf("the stopped issue = %+v, want generation %d held from admitted for its stopped task", issue, tc.generation)
			}
			wantWorkers := 0
			if tc.readyClaim {
				wantWorkers = 1
				if held := issue.Workers[claim.RoleImplementer].Claim; held.State != string(api.ClaimWordOf(supervise.StateReady)) || held.InTurn == nil || *held.InTurn ||
					held.Session != kept.Session || held.ServingGeneration != kept.ServingGeneration {
					t.Fatalf("the stopped issue shows implementer %+v, want the earlier ready claim serving generation %d in %s", held, kept.ServingGeneration, kept.Session)
				}
			}
			if len(issue.Workers) != wantWorkers {
				t.Fatalf("the stopped issue has workers %+v, want %d retained workers and no new worker", issue.Workers, wantWorkers)
			}
			current := readPlan(tc.generation)
			if current == nil || current.Version.Issue != key || current.Version.Generation != tc.generation || len(current.Tasks) != 1 {
				t.Fatalf("the stopped run's plan = %+v, want one task on %s at generation %d", current, key, tc.generation)
			}
			task := current.Tasks[0]
			if task.Issue != key || task.Generation != tc.generation || task.Task != stop.Task || task.State != record.TaskStopped || task.Place != (record.TaskPlace{}) || task.StoppedReason == "" {
				t.Fatalf("the stopped task = %+v, want %s stopped at no act at generation %d with its reason", task, stop.Task, tc.generation)
			}
			if stop.Task == planmodel.DefaultTask {
				if v := current.Version; v.Source != record.PlanSourceDefault || v.ArtifactID != "" || v.Version != 0 {
					t.Fatalf("the settled plan = %+v, want the default steps, not the earlier owner's plan", v)
				}
			} else {
				if v := current.Version; v.Source != record.PlanSourceOwner || v.ArtifactID != given.Plan.ArtifactID || v.Version != given.Plan.Version || v.GivenBy != owner {
					t.Fatalf("the settled plan = %+v, want the owner's version %+v", v, given.Plan)
				}
				if task.BlockText != given.Plan.Tasks[0].Text || !reflect.DeepEqual(current.Steps[tc.task], []record.PlanStep{
					{Issue: key, Generation: tc.generation, Task: tc.task, Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
					{Issue: key, Generation: tc.generation, Task: tc.task, Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
				}) {
					t.Fatalf("the stopped task's text and steps = %q, %+v; want its owner's %s task", task.BlockText, current.Steps[tc.task], tc.task)
				}
			}
			assertEarlierPlans("the successful stop")
			assertKept("after the successful stop")
			var starts int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' in ('start', 'step_stop') and payload->>'role' <> 'architect'
				and (payload->>'generation')::bigint = $2`, key, int64(tc.generation)).Scan(&starts); err != nil || starts != 0 {
				t.Fatalf("generation %d owes %d worker starts or step stops, %v; want none before its first step", tc.generation, starts, err)
			}
			for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
				token, err := claim.NewToken(project, key, role)
				if err != nil {
					t.Fatal(err)
				}
				if launches := launchesOf(rt, token); len(launches) != 0 {
					t.Fatalf("the runtime launched %s %d times, want no worker before the stopped task's first step", token, len(launches))
				}
			}
		})
	}
}

func stopSelectedTaskBeforeLaunch(t *testing.T) {
	nats := workflowNATS(t)
	proof := newLiveProofOn(t, nats)
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats})
	r := newOwnerStepsRig(t, proof, board, 1, config.Project{}, func(r *ownerStepsRig) {
		r.cfg.DispatchTokenBroker = true
	})
	const task = "document"
	artifact := r.document("plan.md", ":::plan_task{#document role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the typed plan = %d %s, want 200", status, body)
	}
	view := func() dispatch.WorkflowSnapshot {
		t.Helper()
		var snapshot dispatch.WorkflowSnapshot
		if err := r.personRead("/api/v2/issues/"+r.key+"/workflow", &snapshot); err != nil {
			t.Fatalf("read the selected Dispatch workflow: %v", err)
		}
		return snapshot
	}
	before := view()
	if before.Plan == nil || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != artifact ||
		before.Plan.Version == nil || *before.Plan.Version != 1 || len(before.Tasks) != 1 ||
		before.Tasks[0].ID != task || before.Tasks[0].Attempt != "" || before.Tasks[0].Cancelled {
		t.Fatalf("the selected workflow = %+v, want the document task selected with no attempt", before)
	}
	stop := func(id string) (int, []byte) {
		t.Helper()
		return r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
			GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, Task: id,
		}, false)
	}
	status, body := stop("obsolete")
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusNotFound || refusal.Code != "TASK_NOT_FOUND" {
		t.Fatalf("stop of absent task = %d %s, %v, want TASK_NOT_FOUND", status, body, err)
	}
	after := view()
	if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) {
		t.Fatalf("the refused stop changed the selected plan or its unstarted task: before %+v, after %+v", before, after)
	}
	if status, body := stop(task); status != http.StatusOK {
		t.Fatalf("stop of selected Dispatch task %s (key %s, plan %s, no attempt) = %d %s, want 200",
			task, before.Tasks[0].Key, before.Plan.ID, status, body)
	}
	stopped := view()
	if !reflect.DeepEqual(stopped.Plan, before.Plan) || len(stopped.Tasks) != 1 {
		t.Fatalf("stopping the selected task changed its plan: %+v", stopped)
	}
	slot := stopped.Tasks[0]
	if slot.Key != before.Tasks[0].Key || slot.Attempt != "" || slot.ClosedAt == nil || slot.ReleaseID == "" || slot.Ready || slot.LaunchReady || slot.Cancelled {
		t.Fatalf("stop did not mute exactly the selected unstarted task: %+v", slot)
	}
	if status, body := stop(task); status != http.StatusOK {
		t.Fatalf("repeat stop = %d %s, want 200", status, body)
	}
	if again := view(); !reflect.DeepEqual(stopped.Tasks, again.Tasks) {
		t.Fatalf("repeat stop changed custody: before %+v, after %+v", stopped.Tasks, again.Tasks)
	}
}
