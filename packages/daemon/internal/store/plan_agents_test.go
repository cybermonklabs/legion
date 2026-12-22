package store

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Named agents retain their own roles; configured canonical role slots need no inventory entry.
// Earlier generations, other projects, owner steps and unnamed configured steps contribute none.
func TestThePlanAgentsAreTheAgentsOfThePlanInForce(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	givenAt := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	issue := func(key, project string, generation uint64) record.Issue {
		return record.Issue{Key: key, Tree: key, Project: project, Title: key, Generation: generation,
			Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	}
	put := func(tx pgx.Tx, key string, generation uint64, steps []record.PlanStep) error {
		owner, err := claim.NewToken("legion", key, claim.RoleArchitect)
		if err != nil {
			return err
		}
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: givenAt}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "t", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		for i := range steps {
			steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = key, generation, "t", i+1
		}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := put(tx, "LEGION-208", 1, []record.PlanStep{
			{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Role: "tester", Type: plan.TypeTesting, Agent: "tester-3"},
		}); err != nil {
			return err
		}
		if err := put(tx, "LEGION-208", 2, []record.PlanStep{
			{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
			{Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
			{Role: "tester", Type: plan.TypeTesting, AgentKey: "a", Agent: "implementer"},
			{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-2"},
			{Role: "planner", Type: plan.TypePlanning, Agent: ""},
			{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner", Agent: "acceptance"},
		}); err != nil {
			return err
		}
		if err := put(tx, "OTHER-7", 1, []record.PlanStep{{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer-9"}}); err != nil {
			return err
		}
		// Each issue is seeded over its plan's rows (recordtest.SeedAt), in implementing, but the
		// one with no plan rows, which stands at admitted: a working phase stands on plan rows.
		for _, seeded := range []struct {
			issue record.Issue
			at    phase.Phase
		}{{issue("LEGION-208", "LEGION", 2), phase.Implementing}, {issue("LEGION-209", "LEGION", 1), phase.Admitted},
			{issue("OTHER-7", "OTHER", 1), phase.Implementing}} {
			if _, err := recordtest.SeedAt(ctx, tx, records, seeded.issue, seeded.at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the issues and their plans: %v", err)
	}

	want := map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer, "implementer-2": claim.RoleImplementer}
	got, err := st.PlanAgents(ctx, "legion", "LEGION-208")
	if err != nil || !maps.Equal(got, want) {
		t.Fatalf("PlanAgents(LEGION-208) = %v, %v; want %v", got, err, want)
	}
	for _, key := range []string{"LEGION-209", "OTHER-7"} {
		if got, err := st.PlanAgents(ctx, "legion", key); err != nil || len(got) != 0 {
			t.Errorf("PlanAgents(%s) = %v, %v; want none", key, got, err)
		}
	}
}

func TestProductionCheckSlotsAreProvisionedBeforeAnyCheckOpens(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := t.Context()
	records := record.NewStore()
	const key = "LEGION-208"
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Generation: 1, Status: "in_progress", Rank: "A",
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		owner, err := claim.NewToken("legion", key, claim.RoleArchitect)
		if err != nil {
			return err
		}
		v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Now()}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{
			{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Make A.", State: record.TaskWaiting},
			{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Make B.", State: record.TaskWaiting},
		}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	enabled := pods.WithProductionCheckRole(ctx, claim.RoleTester)
	want := map[claim.Agent]claim.Role{"chk-1-1": claim.RoleTester, "chk-1-2": claim.RoleTester}
	if got, err := st.PlanAgents(enabled, "legion", key); err != nil || !maps.Equal(got, want) {
		t.Fatalf("checker slots before a merge = %v (%v), want %v", got, err, want)
	}
	if got, err := st.PlanAgents(ctx, "legion", key); err != nil || len(got) != 0 {
		t.Fatalf("checker slots while production checks are off = %v (%v), want none", got, err)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		opened := time.Now()
		worker, err := claim.AgentToken("legion", key, "chk-1-1")
		if err != nil {
			return err
		}
		return records.PutProductionCheck(ctx, tx, record.ProductionCheck{
			Issue: key, Tree: key, Project: "LEGION", Repo: "acme/widgets", Number: 3, MergeSHA: "merged",
			OpenedAt: opened, BoundAt: opened.Add(time.Hour), Role: claim.RoleTester, Worker: worker, Generation: 1,
		})
	}); err != nil {
		t.Fatal(err)
	}
	want = map[claim.Agent]claim.Role{"chk-1-1": claim.RoleTester}
	if got, err := st.PlanAgents(ctx, "legion", key); err != nil || !maps.Equal(got, want) {
		t.Fatalf("checker slots after disabling new checks = %v (%v), want the still-open check's slot %v", got, err, want)
	}
}

// A plan edit before claim creation changes the role its first start will use. Once the claim
// exists, its recorded role survives removal of that first place. Slots and starts must agree.
// Controls: always reading the current plan fails the claim-created case; always using run
// history fails the pre-claim case. Neither case may rewrite an earlier run's stored worker.
func TestAPlanAgentsSlotAndStartUseTheSameRoleAfterItsFirstPlaceIsRemoved(t *testing.T) {
	t.Parallel()
	for _, delivered := range []bool{false, true} {
		t.Run(map[bool]string{false: "start awaiting delivery", true: "claim created"}[delivered], func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx, records := t.Context(), record.NewStore()
			const key = "LEGION-214"
			at := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
			token, err := claim.AgentToken("legion", key, "impl-a")
			if err != nil {
				t.Fatal(err)
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Generation: 1,
					Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
				if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: claim.Token("legion-legion-legion-214-architect"), GivenAt: at}
				task := record.PlanTask{Issue: key, Generation: 1, Task: "original", PlanVersion: 1,
					BlockText: "Implement it.", State: record.TaskRunning,
					Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}}
				step := record.PlanStep{Issue: key, Generation: 1, Task: task.Task, Position: 1,
					Role: "implementer", Type: plan.TypeImplementation, AgentKey: "k", Agent: "impl-a"}
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
					return err
				}
				run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task.Task),
					record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.RunStart{Claim: token, StartedAt: at,
						Record: func(record.StepRef) record.StepRecord {
							return record.StepRecord{Task: task.Task, Step: 1, Kind: record.PlaceStep,
								Role: step.Role, Agent: string(token), Generation: 1, StartedAt: &at}
						}})
				if err != nil {
					return err
				}
				if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
				if err := records.StopTask(ctx, tx, run.Ref.Task(), "Replace the original task."); err != nil {
					return err
				}
				if err := records.DeleteTasks(ctx, tx, key, 1, []string{task.Task}); err != nil {
					return err
				}
				version.Version = 2
				task.Task, task.PlanVersion, task.BlockText = "remaining", 2, "Test it."
				task.State, task.Place = record.TaskWaiting, record.TaskPlace{}
				step.Task, step.Role, step.Type = task.Task, "tester", plan.TypeTesting
				return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step})
			}); err != nil {
				t.Fatalf("replace the original place: %v", err)
			}
			if delivered {
				if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: key, Issue: key,
					Role: claim.RoleImplementer, Generation: 1, State: supervise.StateIdle, SessionAgent: "key:k"}); err != nil {
					t.Fatalf("record the delivered start's claim: %v", err)
				}
			}
			ownRole := claim.RoleTester
			if delivered {
				ownRole = claim.RoleImplementer
			}
			agents, err := st.PlanAgents(ctx, "legion", key)
			want := map[claim.Agent]claim.Role{"impl-a": ownRole}
			if err != nil || !maps.Equal(agents, want) {
				t.Fatalf("the plan's slot roles = %v, %v; want %v", agents, err, want)
			}
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				stored, err := records.Plan(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				step := stored.Steps["remaining"][0]
				worker, err := record.StepRunClaim("legion", key, claim.RoleTester, step, true)
				if err != nil {
					return err
				}
				wantWorker := token
				if delivered {
					if wantWorker, err = claim.NewToken("legion", key, claim.RoleTester); err != nil {
						return err
					}
				}
				if step.OfAnotherRole != delivered || worker != wantWorker {
					t.Fatalf("the remaining step = %+v, worker %s; want %s", step, worker, wantWorker)
				}
				prior, found, err := records.LatestRun(ctx, tx, key,
					record.StepPlace{Task: "original", Kind: record.PlaceStep, Place: 1})
				if err != nil || !found || prior.Claim != token || prior.Role != claim.RoleImplementer {
					t.Fatalf("the original run = %+v (%t, %v); want its stored implementer role and %s", prior, found, err, token)
				}
				return nil
			}); err != nil {
				t.Fatalf("read the remaining step's start: %v", err)
			}
		})
	}
}

// A retained canonical role name cannot become another role's claim before its first start.
// checker is configured but absent from all current plan/claim rows: only configuration can
// reserve its identity. Controls: ignoring reservations gives the tester implementer's canonical
// token; using only built-in or recorded roles gives it checker in the second case.
func TestARetainedRoleNameCannotTakeAnotherRolesClaimOrSlot(t *testing.T) {
	t.Parallel()
	for _, reserved := range []claim.Role{claim.RoleImplementer, "checker"} {
		t.Run(string(reserved), func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
			deployment.Roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
			ctx := pods.WithClaimRoles(t.Context(), pods.ClaimRolesOf(deployment))
			records := record.NewStore()
			const key = "LEGION-215"
			var workName claim.Agent
			if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				issue := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Generation: 1,
					Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
				if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
					return err
				}
				version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
					Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-215-architect", GivenAt: time.Now().UTC()}
				original := record.PlanTask{Issue: key, Generation: 1, Task: "original", PlanVersion: 1,
					BlockText: "Original work.", State: record.TaskWaiting}
				earlier := record.NameAgents(nil, nil, nil, []record.PlanStep{
					{Issue: key, Generation: 1, Task: original.Task, Position: 1, Role: string(reserved),
						Type: deployment.Roles[string(reserved)].Type, AgentKey: "k"},
				})
				if err := records.PutPlan(ctx, tx, version, []record.PlanTask{original}, earlier); err != nil {
					return err
				}
				held, err := records.KeyNames(ctx, tx, key)
				if err != nil {
					return err
				}
				if err := records.DeleteTasks(ctx, tx, key, 1, []string{original.Task}); err != nil {
					return err
				}
				next := record.NameAgents(nil, held, nil, []record.PlanStep{
					{Issue: key, Generation: 1, Task: "test", Position: 1, Role: "tester", Type: plan.TypeTesting, AgentKey: "k"},
					{Issue: key, Generation: 1, Task: "work", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
				})
				if next[0].Agent != claim.Agent(reserved) || next[0].Agent == next[1].Agent {
					t.Fatalf("retained/fresh names = %s/%s; want key k to retain %s without giving it to a fresh agent",
						next[0].Agent, next[1].Agent, reserved)
				}
				workName = next[1].Agent
				version.Version = 2
				tasks := []record.PlanTask{
					{Issue: key, Generation: 1, Task: "test", PlanVersion: 2, BlockText: "Test it.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
					{Issue: key, Generation: 1, Task: "work", PlanVersion: 2, BlockText: "Implement it.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				}
				if err := records.PutPlan(ctx, tx, version, tasks, next); err != nil {
					return err
				}
				claims, err := records.IssueClaims(ctx, tx, "legion", key)
				if err != nil {
					return err
				}
				if len(claims) != 0 {
					t.Fatalf("premise: the issue already has claims: %+v", claims)
				}
				stored, err := records.Plan(ctx, tx, key, 1)
				if err != nil {
					return err
				}
				if reserved == "checker" {
					for _, steps := range stored.Steps {
						for _, step := range steps {
							if step.Role == string(reserved) {
								t.Fatal("premise: checker still has a plan role row")
							}
						}
					}
				}
				testStep, workStep := stored.Steps["test"][0], stored.Steps["work"][0]
				tester, err := record.StepRunClaim("legion", key, claim.RoleTester, testStep, true)
				if err != nil {
					return err
				}
				worker, err := record.StepRunClaim("legion", key, claim.RoleImplementer, workStep, true)
				if err != nil {
					return err
				}
				own, err := claim.NewToken("legion", key, claim.RoleTester)
				if err != nil {
					return err
				}
				forbidden, err := claim.NewToken("legion", key, reserved)
				if err != nil {
					return err
				}
				if !testStep.OfAnotherRole || tester != own || tester == forbidden || tester == worker {
					t.Fatalf("test/work claims = %s/%s, plan step %+v; want distinct roles, tester %s and never %s",
						tester, worker, testStep, own, forbidden)
				}
				running, err := records.RunningSteps(ctx, tx, issue, record.PhaseCopy{Phase: phase.Implementing})
				if err != nil {
					return err
				}
				if len(running) != 2 {
					t.Fatalf("running projections = %+v; want both independent tasks", running)
				}
				for _, step := range running {
					if step.Task == "test" && (step.Agent != claim.Agent(reserved) || step.RunsAsAgent != "tester") {
						t.Fatalf("the tester's running projection = %+v; want retained logical name and tester claim", step)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			agents, err := st.PlanAgents(ctx, "legion", key)
			want := map[claim.Agent]claim.Role{workName: claim.RoleImplementer}
			if err != nil || !maps.Equal(agents, want) {
				t.Fatalf("plan slots = %v (%v), want %v: the tester uses its canonical tester slot, never %s's App",
					agents, err, want, reserved)
			}
		})
	}
}

// Before any claim exists, a key's stored name and the role that owns it agree, whatever order the
// owner's document lists its tasks in. The plan lists build-a (implementer, no key), build-b
// (implementer:k) and audit (needs build-b, reviewer:k), in that order. audit is k's first task by
// task id, so the store's own-role read gives k to reviewer, and k is named reviewer. build-b's
// implementer step starts on the implementer's own claim beside build-a's, the accepted cost until
// one claim spans roles. No claim serves two roles, and no step runs in a slot whose
// App is another role's: the slot of each step's claim is that claim's plan agent's, holding that
// agent's own role, or the step role's own.
//
// Control: naming agents in the document's order names k implementer-2, a numbered implementer,
// while the own-role read gives k to reviewer, so audit's reviewer step runs on implementer-2.
func TestAKeysNameAgreesWithTheRoleThatOwnsItWhateverTheTaskOrder(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx, records := t.Context(), record.NewStore()
	const key = "LEGION-216"
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "build-a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
		{Issue: key, Generation: 1, Task: "build-b", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "k"},
		{Issue: key, Generation: 1, Task: "audit", Position: 1, Role: "reviewer", Type: plan.TypeReview, AgentKey: "k"},
	}
	named := record.NameAgents(nil, nil, nil, steps)
	for i, step := range named {
		if step.Task != steps[i].Task || step.Position != steps[i].Position || steps[i].Agent != "" {
			t.Fatalf("NameAgents gave back step %d as %+v over input %+v: want the input's order, unchanged", i, step, steps[i])
		}
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Generation: 1,
			Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-216-architect", GivenAt: time.Now().UTC()}
		var tasks []record.PlanTask
		for _, step := range steps {
			task := record.PlanTask{Issue: key, Generation: 1, Task: step.Task, PlanVersion: 1, BlockText: "Do " + step.Task + ".",
				State: record.TaskWaiting}
			if step.Task == "audit" {
				task.Needs = []string{"build-b"}
			}
			tasks = append(tasks, task)
		}
		return records.PutPlan(ctx, tx, version, tasks, named)
	}); err != nil {
		t.Fatalf("put the plan: %v", err)
	}
	agents, err := st.PlanAgents(ctx, "legion", key)
	if want := (map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "reviewer": claim.RoleReviewer}); err != nil || !maps.Equal(agents, want) {
		t.Fatalf("the plan's agents and their own roles = %v (%v), want %v: k named for reviewer, the role that owns it", agents, err, want)
	}
	nameRole := func(name claim.Agent) claim.Role {
		if role, numbered := claim.NumberedAgentRole(string(name), claim.Roles); numbered {
			return role
		}
		return claim.Role(name)
	}
	for name, own := range agents {
		if nameRole(name) != own {
			t.Fatalf("the agent %s is owned by %s: its stored name is another role's", name, own)
		}
	}
	served := map[claim.Token]claim.Role{}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		for _, task := range []string{"build-a", "build-b", "audit"} {
			step := stored.Steps[task][0]
			worker, err := record.StepRunClaim("legion", key, claim.Role(step.Role), step, true)
			if err != nil {
				return err
			}
			if role, ok := served[worker]; ok && role != claim.Role(step.Role) {
				t.Fatalf("the claim %s serves %s and %s's %s step: one claim of two roles", worker, role, task, step.Role)
			}
			served[worker] = claim.Role(step.Role)
			_, name, _ := worker.Cut()
			slot, planned := agents[name]
			if !planned {
				slot = claim.Role(name)
			}
			if slot != claim.Role(step.Role) {
				t.Fatalf("%s's %s step runs on %s, whose slot holds the App of %s", task, step.Role, worker, slot)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("read the plan's starts: %v", err)
	}
	implementer, err := claim.NewToken("legion", key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	reviewer, err := claim.NewToken("legion", key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	if want := (map[claim.Token]claim.Role{implementer: claim.RoleImplementer, reviewer: claim.RoleReviewer}); !maps.Equal(served, want) {
		t.Fatalf("the claims the plan's steps start on = %v, want %v", served, want)
	}
}

// A shared key keeps its logical name, but a plan-defined step of another role needs its own
// canonical slot as well. The runtime has no configured slot for that role.
func TestThePlanInventoryIncludesEveryEffectiveSlotOfASharedKey(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "Probe",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A", LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "a"},
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 2, Role: "prober", Type: plan.TypeTesting, AgentKey: "a"},
		{Issue: issue.Key, Generation: 1, Task: "a", Position: 3, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
	})
	if steps[0].Agent != "implementer" || steps[1].Agent != "implementer" || steps[2].AgentName() != "" {
		t.Fatalf("the production naming premise = %+v", steps)
	}
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1,
			ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenBy: "legion-legion-legion-208-architect", GivenAt: time.Now().UTC()},
			[]record.PlanTask{{Issue: issue.Key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build and probe.", State: record.TaskWaiting}}, steps); err != nil {
			return err
		}
		if err := records.PutPlanRoles(ctx, tx, issue.Key, 1, 1, []record.PlanRole{{Issue: issue.Key, Generation: 1, PlanVersion: 1,
			Role: "prober", Type: plan.TypeTesting, Prompt: "Probe the change."}}); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, issue.Key, 1)
		if err != nil {
			return err
		}
		prober, err := record.StepRunClaim("legion", issue.Key, "prober", stored.Steps["a"][1], true)
		if err != nil || prober != "legion-legion-legion-208-prober" {
			t.Fatalf("the prober's resolved step starts on %s, %v; want its canonical claim", prober, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	want := map[claim.Agent]claim.Role{"implementer": claim.RoleImplementer, "prober": "prober"}
	if got, err := st.PlanAgents(ctx, "legion", issue.Key); err != nil || !maps.Equal(got, want) {
		t.Fatalf("PlanAgents = %v, %v, want %v", got, err, want)
	}
}
