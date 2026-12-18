package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// implementersOfTwoTasks records a child of a root, standing in implementing at
// generation 1, whose plan holds tasks a and b, each `implementer`, a's step under the agent impl-a
// and b's under impl-b, and c, `tester`, which needs both and waits. b runs at its implementer's
// step, and so does a where aRuns; otherwise a waits.
func implementersOfTwoTasks(t *testing.T, h *harness, aRuns bool) {
	t.Helper()
	const root, key = "LEGION-208", "LEGION-209"
	if _, err := h.store.OpenTreeLifecycle(h.ctx, testProject, root, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", root, err)
	}
	parent := root
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", State: record.TaskWaiting, Needs: []string{"a", "b"}},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"},
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
	}
	running := []string{"b"}
	if aRuns {
		running = []string{"a", "b"}
	}
	if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		for _, task := range running {
			if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, task), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
				return err
			}
			token, err := claim.AgentToken(testProject, key, claim.Agent("impl-"+task))
			if err != nil {
				return err
			}
			if _, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, task), record.TaskPlace{Kind: record.PlaceStep, Position: 1},
				record.RunStart{Claim: token, StartedAt: v.GivenAt, Entry: record.RunEntry{Entry: 1},
					Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: task, Step: 1, Kind: record.PlaceStep, Role: string(claim.RoleImplementer),
							Agent: string(token), Generation: 1, StartedAt: &v.GivenAt}
					}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	h.recordIssue(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject,
		Title: key, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
}

// A request that names a claim by its issue and role reaches the agent of one task's step: on
// the child, whose plan's tasks a and b each run a step of the implementer under agents of their
// own (implementersOfTwoTasks), the operator's spawn of the implementer that names no task, and
// the controller's retry of the implementer that names neither a task nor a claim, are refused
// 409, naming tasks a and b, and launch nothing; the spawn that names task b launches b's agent
// impl-b. Where b alone runs a step of the implementer, the spawn that names no task launches
// impl-b, the agent of that one step.
//
// The fault it catches is resolving the role without its selected task or run. The control is
// workerToken returning claim.NewToken(s.project, issue, role) before its run selection:
// each request reaches the implementer's own claim, which works no step of the plan.
func TestARequestByRoleOfAnIssueOfSeveralTasksReachesTheAgentOfItsTask(t *testing.T) {
	t.Parallel()
	implB, err := claim.AgentToken(testProject, "LEGION-209", "impl-b")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		aRuns    bool
		planTask string
		// controller asks the controller's retry in place of the operator's spawn.
		controller bool
		// refused says the request is refused 409 naming tasks a and b; else it launches impl-b.
		refused bool
	}{
		{name: "the spawn of a role two tasks run a step of, naming no task", aRuns: true, refused: true},
		{name: "the controller's retry of a role two tasks run a step of", aRuns: true, controller: true, refused: true},
		{name: "the spawn naming task b", aRuns: true, planTask: "b"},
		{name: "the spawn while b alone runs a step of the role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _ := retryHarness(t)
			implementersOfTwoTasks(t, h, tc.aRuns)

			recorder := h.operator(http.MethodPost, "/legion/v1/operator/claims", SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209",
				Role: claim.RoleImplementer, Prompt: "role prompt", PlanTask: tc.planTask})
			if tc.controller {
				recorder = h.request(http.MethodPost, "/legion/v1/agents/retry",
					ClaimRequest{GrantID: controllerGrant(t, h).GrantID, Issue: "LEGION-209", Role: string(claim.RoleImplementer)}, nil)
			}

			if tc.refused {
				if recorder.Code != http.StatusConflict || !strings.Contains(recorder.Body.String(), "tasks a, b of LEGION-209") {
					t.Fatalf("%s = %d %s, want 409 naming tasks a, b", tc.name, recorder.Code, recorder.Body)
				}
				if spawns := h.runtime.CallsOf("Spawn"); len(spawns) != 0 {
					t.Fatalf("%s launched %+v, want nothing", tc.name, spawns)
				}
				return
			}
			if recorder.Code != http.StatusCreated {
				t.Fatalf("%s = %d, want 201; body %s", tc.name, recorder.Code, recorder.Body)
			}
			var got OperatorClaim
			decodeInto(t, recorder, &got)
			if got.Token != implB {
				t.Fatalf("%s spawned %s, want b's agent %s", tc.name, got.Token, implB)
			}
		})
	}
}

// A planned step reads its own run even when a sibling or an earlier step of its role has a
// higher entry. With no own run yet, its worker is the claim its start will record, not that
// other run's claim. This covers running-step and before-entry lookups, with one task and several.
// The control is workerToken replacing its LatestRun place lookup with EntryRuns followed by
// record.RoleEntryRun for the role. That selects the stale entry 50 instead of task a's own run
// or its pre-run claim.
func TestAWorkerLookupReadsTheSelectedStepsOwnRow(t *testing.T) {
	t.Parallel()
	for _, several := range []bool{false, true} {
		for _, running := range []bool{false, true} {
			for _, ownRow := range []bool{false, true} {
				name := "one task"
				if several {
					name = "several tasks"
				}
				if running {
					name += "/running"
				} else {
					name += "/before entry"
				}
				if ownRow {
					name += "/own row"
				} else {
					name += "/no own row"
				}
				t.Run(name, func(t *testing.T) {
					h, _ := retryHarness(t)
					const key = "LEGION-209"
					seedIssueAt(t, h, key, phase.Admitted)
					v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
						GivenBy: "owner", GivenAt: time.Date(2026, 11, 17, 6, 0, 0, 0, time.UTC)}
					tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting}}
					steps := []record.PlanStep{{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"}}
					if several {
						tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Task b.", State: record.TaskWaiting})
						steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"})
					} else {
						steps = append(steps, record.PlanStep{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "implementer", Type: "implementation", Agent: "stale-worker"})
					}
					want, err := claim.AgentToken(testProject, key, "implementer")
					if err != nil {
						t.Fatal(err)
					}
					stale, err := claim.AgentToken(testProject, key, "stale-worker")
					if err != nil {
						t.Fatal(err)
					}
					if ownRow {
						want, err = claim.AgentToken(testProject, key, "recorded-worker")
						if err != nil {
							t.Fatal(err)
						}
					}
					records := record.NewStore()
					if err := store.Transact(h.ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
						if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
							return err
						}
						if running {
							if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning); err != nil {
								return err
							}
						}
						staleTask, stalePlace := "a", 2
						if several {
							staleTask, stalePlace = "b", 1
						}
						type seededRun struct {
							task  string
							place int
							token claim.Token
							entry int64
							open  bool
						}
						seeds := []seededRun{{staleTask, stalePlace, stale, 50, false}}
						if ownRow {
							seeds = append(seeds, seededRun{"a", 1, want, 2, running})
						}
						for _, seed := range seeds {
							run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, seed.task),
								record.TaskPlace{Kind: record.PlaceStep, Position: seed.place},
								record.RunStart{Claim: seed.token, StartedAt: v.GivenAt, Entry: record.RunEntry{Entry: seed.entry},
									Record: func(record.StepRef) record.StepRecord {
										return record.StepRecord{Task: seed.task, Step: seed.place, Kind: record.PlaceStep,
											Role: string(claim.RoleImplementer), Agent: string(seed.token), Generation: 1, StartedAt: &v.GivenAt}
									}})
							if err != nil {
								return err
							}
							if !seed.open {
								if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
									return err
								}
							}
						}
						return nil
					}); err != nil {
						t.Fatalf("seed the step rows: %v", err)
					}
					s := &server{pool: h.store.Pool(), records: records, project: testProject}
					got, err := s.workerToken(h.ctx, key, claim.RoleImplementer, "a")
					if err != nil || got != want {
						t.Fatalf("worker of task a = %s, %v; want %s, not the other row's %s", got, err, want, stale)
					}
				})
			}
		}
	}
}
