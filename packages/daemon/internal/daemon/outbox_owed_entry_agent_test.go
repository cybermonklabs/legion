package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// An owed-entry start carries its step's agent through SendOwedEntry and the outbox to the supervisor.
// The implementer case runs alone.
// Each joined case resumes the later step of tester+reviewer or reviewer+tester.
// The plan-critic case resumes the step after the join of a role of type review the issue's plan
// defines and the deployment does not, whose start carries its step's agent as every role's does.
// The request keeps the join's leading phase, which the outbox's phase fence checks.
// After execution, a claim that holds the intended agent must retain SessionAgent and ses-held.
// That case adds one Resume call and no Spawn call.
// A claim that holds another agent must add one Spawn call, with no Resume call or reuse of ses-held.
// The fault: the owed-entry start named no agent, so the claim took whatever session it held.
func TestAnOwedEntryStartCarriesItsStepsAgentToTheClaim(t *testing.T) {
	t.Parallel()
	otherAgent := stepplan.Agent{Task: "p", Place: 2}.ID()
	critic := record.PlanRole{Role: "critic", PlanVersion: 2, Type: stepplan.TypeReview, Prompt: "# Critic"}
	for _, line := range []struct {
		name  string
		at    phase.Phase
		roles []claim.Role
		// together is the place of the step that runs together with the step before it, 0 for none.
		together int
		place    int
		start    int
		planned  []record.PlanRole
	}{
		{name: "unjoined", at: phase.Implementing, roles: []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester}, place: 1, start: 1},
		{name: "tester+reviewer", at: phase.Testing, roles: []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer}, together: 3, place: 2, start: 3},
		{name: "reviewer+tester", at: phase.Reviewing, roles: []claim.Role{claim.RoleImplementer, claim.RoleReviewer, claim.RoleTester}, together: 3, place: 2, start: 3},
		{name: "tester+reviewer critic", at: phase.Step, roles: []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, "critic"}, together: 3, place: 4, start: 4,
			planned: []record.PlanRole{critic}},
	} {
		stepAgent := stepplan.Agent{Task: "p", Place: line.start}.ID()
		role := line.roles[line.start-1]
		for _, tc := range []struct {
			name string
			// held is the agent the claim records before the owed start; resumes is whether the owed
			// start keeps that session rather than beginning one of its own.
			held    stepplan.AgentID
			resumes bool
		}{
			{name: "the claim holds the step's own agent", held: stepAgent, resumes: true},
			{name: "the claim holds another agent's session", held: otherAgent},
		} {
			t.Run(line.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := context.Background()
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				const key = "LEGION-208"
				issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: key, Title: "Workflow", Phase: line.at, Generation: 1, Status: "in_progress"}

				owner := mustClaimToken(t, key, claim.RoleArchitect)
				roles := stepplan.BuiltinRoles()
				for _, defined := range line.planned {
					roles[defined.Role] = stepplan.RoleDef{Name: defined.Role, Type: defined.Type}
				}
				var planSteps []record.PlanStep
				for i, stepRole := range line.roles {
					planSteps = append(planSteps, record.PlanStep{Issue: key, Generation: 1, Task: "p", Position: i + 1, Role: string(stepRole),
						Type: roles[string(stepRole)].Type, Together: i+1 == line.together})
				}
				steps := record.NameAgents(nil, nil, nil, planSteps)
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)}
				task := record.PlanTask{Issue: key, Generation: 1, Task: "p", PlanVersion: 2, BlockText: "Build the widget.",
					State: record.TaskWaiting}
				// SeedAt moves the waiting task to its step and opens the leading run.
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
						return err
					}
					planned := slices.Clone(line.planned)
					for i := range planned {
						planned[i].Issue, planned[i].Generation = key, 1
					}
					if len(planned) > 0 {
						return records.PutPlanRoles(ctx, tx, key, 1, 2, planned)
					}
					return nil
				}); err != nil {
					t.Fatalf("write the plan: %v", err)
				}
				putOutboxIssue(t, pool, records, issue)
				token := mustClaimToken(t, key, role)
				// The later member of a join needs its own open run as well as the leading
				// member's. Give the selected run the entry that SendOwedEntry must carry.
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					plan, err := records.Plan(ctx, tx, key, issue.Generation)
					if err != nil {
						return err
					}
					if plan == nil || len(plan.Tasks) != 1 {
						return fmt.Errorf("the issue has no single-task plan")
					}
					if plan.Tasks[0].State != record.TaskRunning || plan.Tasks[0].Place != (record.TaskPlace{Kind: record.PlaceStep, Position: line.place}) {
						return fmt.Errorf("the task stands at %+v, want running at step %d", plan.Tasks[0], line.place)
					}
					runs, err := records.OpenRuns(ctx, tx, []string{key})
					if err != nil {
						return err
					}
					for _, run := range runs {
						if run.Ref.Task() == plan.Tasks[0].ID && run.Ref.Position() == line.start && run.Ref.Kind() == record.PlaceStep {
							if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
								return err
							}
						}
					}
					at := time.Now().UTC()
					place := record.TaskPlace{Kind: record.PlaceStep, Position: line.start}
					_, err = records.StartRun(ctx, tx, plan.Tasks[0].ID, place, record.RunStart{Claim: token, StartedAt: at,
						Entry: record.RunEntry{Entry: 3, Task: fmt.Sprintf("Continue the widget. Issue: %s. Phase: %s.", key, line.at)},
						Record: func(ref record.StepRef) record.StepRecord {
							return record.StepRecord{ID: workflow.StepID(key, issue.Generation, ref.Place(), ref.Starts()), Task: "p",
								Step: line.start, Kind: record.PlaceStep, Role: string(role), Agent: string(token), Generation: issue.Generation, StartedAt: &at}
						}})
					if err != nil {
						return err
					}
					return records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: token, StepTask: "p", StepPlace: line.start})
				}); err != nil {
					t.Fatalf("seed the %s's open run: %v", role, err)
				}

				// A claim the daemon suspended, recording held as the agent of its session ses-held.
				sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
				machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
					Role: role, State: supervise.StateQueued}, "")
				if err != nil {
					t.Fatalf("create the %s's claim: %v", role, err)
				}
				if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token, Exempt: true, Start: supervise.StartWork{Agent: tc.held}}); err != nil {
					t.Fatalf("spawn the held agent: %v", err)
				}
				launch := machine.Claim().Generation
				if err := machine.Handle(ctx, supervise.RequestRegister{Claim: token, Generation: launch, Session: "ses-held", SessionFile: "/tmp/ses-held.jsonl"}); err != nil {
					t.Fatalf("register the held session: %v", err)
				}
				if err := machine.Handle(ctx, supervise.RequestReady{Claim: token, Generation: launch, Session: "ses-held"}); err != nil {
					t.Fatalf("ready the held session: %v", err)
				}
				if err := machine.Handle(ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByDaemon, Reason: "its task was stopped"}); err != nil {
					t.Fatalf("suspend the held agent: %v", err)
				}
				if got := machine.Claim().SessionAgent; got != tc.held {
					t.Fatalf("the claim records the agent %q of its session, want the held %q", got, tc.held)
				}
				spawns, resumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))

				engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
					Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
				if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
					fctx := engine.OpenFact(ctx)
					standing, err := records.Issue(fctx, tx, key)
					if err != nil {
						return err
					}
					if standing == nil {
						return fmt.Errorf("the record holds no issue %s", key)
					}
					stored, err := records.Plan(fctx, tx, key, issue.Generation)
					if err != nil {
						return err
					}
					rows, err := records.Phases(fctx, tx, key)
					if err != nil {
						return err
					}
					runs, err := records.OpenRuns(fctx, tx, []string{key})
					if err != nil {
						return err
					}
					// Admission selects the owed entry's scope and its run through OpenStepWorkers too.
					workers, err := workflow.OpenStepWorkers(*standing, stored, rows, runs)
					if err != nil {
						return err
					}
					for _, worker := range workers {
						if worker.Step.Role != role {
							continue
						}
						if err := engine.SendOwedEntry(fctx, tx, worker.Scope, role, worker.Run); err != nil {
							return err
						}
						return engine.SettleFact(fctx, tx)
					}
					return fmt.Errorf("%s has no open step for %s", key, role)
				}); err != nil {
					t.Fatalf("send the %s the work its entry owes: %v", role, err)
				}

				starts := roleStartRows(t, pool, key, role)
				if len(starts) != 1 {
					t.Fatalf("the %s's owed-entry start rows = %+v, want the one SendOwedEntry wrote", role, starts)
				}
				start := starts[0]
				if start.request.Agent != stepAgent {
					t.Errorf("the owed-entry start names the agent %q, want the step's %q", start.request.Agent, stepAgent)
				}
				if start.request.Phase != line.at {
					t.Fatalf("the owed-entry start names phase %q, want the task's leading phase %q", start.request.Phase, line.at)
				}

				runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
					tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
					acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
						return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
					}},
					owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
					now: time.Now,
				}
				if err := runner.execute(ctx, start.row); err != nil {
					t.Fatalf("run the owed-entry start row: %v", err)
				}
				testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
				if got := machine.Claim().SessionAgent; got != stepAgent {
					t.Errorf("the %s's claim records the agent %q of its session after the start, want the step's %q", role, got, stepAgent)
				}
				nowSpawns, nowResumes := len(rt.CallsOf("Spawn")), len(rt.CallsOf("Resume"))
				if tc.resumes {
					if nowResumes-resumes != 1 || nowSpawns != spawns || machine.Claim().Session != "ses-held" {
						t.Fatalf("the start for the step's own agent made %d spawns and %d resumes, session %q; want the held session resumed once",
							nowSpawns-spawns, nowResumes-resumes, machine.Claim().Session)
					}
					return
				}
				if nowSpawns-spawns != 1 || nowResumes != resumes || machine.Claim().Session == "ses-held" {
					t.Fatalf("the start for another agent made %d spawns and %d resumes, session %q; want one spawn of a new session",
						nowSpawns-spawns, nowResumes-resumes, machine.Claim().Session)
				}
			})
		}
	}
}
