package daemon

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planmodel "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Backlog received before the first step preserves whichever plan the new generation already
// holds, or its lack of a plan. Freeing a slot must not start its first worker while it is parked.
func TestBacklogBeforeAReadmittedIssuesFirstStepKeepsItsPlace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		generation  uint64
		task        string
		stopTask    string
		currentPlan bool
		readyClaim  bool
		todo        bool
		neverMerged bool
	}{
		{name: "a next change without a current plan", generation: 2, task: "document", stopTask: planmodel.DefaultTask},
		{name: "a next change with its own plan", generation: 2, task: "document", stopTask: "document", currentPlan: true},
		{name: "a person's todo opens a next change without a current plan", generation: 2, task: "document", stopTask: planmodel.DefaultTask, todo: true},
		{name: "a person's todo on work confirmed never merged", generation: 2, task: "document", stopTask: "document", todo: true, neverMerged: true},
		{name: "generation 3 with an earlier worker and no plan", generation: 3, task: "a", stopTask: planmodel.DefaultTask, readyClaim: true},
		{name: "generation 3 with an earlier worker and a current plan", generation: 3, task: "a", stopTask: "a", currentPlan: true, readyClaim: true},
		{name: "generation 3 from a person's todo on merged work", generation: 3, task: "a", stopTask: planmodel.DefaultTask, readyClaim: true, todo: true},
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
			// standAtMerge opens the spec gate of generation's run and stands its task at its merge.
			standAtMerge := func(generation uint64) {
				t.Helper()
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.PutGate(ctx, tx, openSpecGate(key, int(generation)))
				}); err != nil {
					t.Fatalf("open the spec gate of %s at generation %d: %v", key, generation, err)
				}
				// Admission's first-phase transition settles the plan and starts its first step.
				// The canonical merge fixture then stands that task at its merge.
				if err := store.Transact(pg.InClass(engine.OpenFact(ctx), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := intake.SerializeFacts(ctx, tx); err != nil {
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
					// A next change keeps its approved design, so with the slot free the todo's own
					// admission pass would start its first step before its owner gives it a plan. The
					// owner's next design version waits for approval instead, and the run opens its gate.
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
			// Another root holds the one slot until after the stop, so passes cannot start this
			// run's first step. A retained ready worker is not a worker started by this run.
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
				// The close judge's transition opens the next generation, not a seeded counter.
				if err := store.Transact(pg.InClass(engine.OpenFact(ctx), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := intake.SerializeFacts(ctx, tx); err != nil {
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
			// A todo's close ends a never-merged earlier task done, as every close does, so each stop is
			// held to the earlier plans as the next generation's opening left them.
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
			startDaemon(t, cfg, o)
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
			move := intake.DispatchIssue{Key: key, ResolvedRepo: startedAgainRepo, Seq: before.LastDispatchSeq + 1,
				Type: "issue.updated", Status: "backlog", Title: before.Title, Rank: before.Rank, HandedOver: true,
				PersonActor: "operator", StatusChanged: true}
			if result, err := apply(ctx, "dispatch", "backlog-before-step:"+key, move); err != nil || result.Refusal != nil {
				t.Fatalf("Dispatch backlog before generation %d's first step: %v, refusal %+v", tc.generation, err, result.Refusal)
			}
			testwait.Eventually(t, "the backlog writer stop to finish", func() bool {
				got := readIssue(t, pool, key)
				return got.DispatchStatus == "backlog" && got.BacklogStopped
			})
			finish(t, pool, records, other)
			passed(t, pool, "after freeing the admission slot")
			if got := readIssue(t, pool, key); got.Generation != tc.generation || got.Phase != phase.Admitted ||
				got.DispatchStatus != "backlog" || got.Hold != nil || got.NextChange != before.NextChange {
				t.Fatalf("the backlogged issue = %+v, want its generation and admitted place preserved", got)
			}
			if current := readPlan(tc.generation); !reflect.DeepEqual(current, beforePlan) {
				t.Fatalf("parking changed generation %d's plan:\n before %+v\n after %+v", tc.generation, beforePlan, current)
			}
			assertEarlierPlans("the backlog move")
			if tc.readyClaim {
				held := storedClaim(t, cfg, kept.Token)
				if held.State != supervise.StateQueued || held.Session != kept.Session || held.SessionFile != kept.SessionFile || held.Generation != kept.Generation {
					t.Fatalf("the old worker after backlog = %+v, want its process ended without forgetting its session", held)
				}
			}
			for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
				token, err := claim.NewToken(project, key, role)
				if err != nil {
					t.Fatal(err)
				}
				if launches := launchesOf(rt, token); len(launches) != 0 {
					t.Fatalf("the runtime launched %s %d times, want no worker while the issue is in backlog", token, len(launches))
				}
			}
		})
	}
}
