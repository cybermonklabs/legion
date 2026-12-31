package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// The boot's relaunch of an unfinished launch and the boot's native task pass both reach the same planner. In
// production the two run on separate goroutines (relaunchUnfinished and the task roster), so either can come
// first; each order must start the planner once. A planner a stop left queued has no relaunch, so the native
// pass alone starts it, and the boot writes no start row for either.
func TestABootWritesNoStartForALaunchItsOwnRelaunchTakesUp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		passFirst bool
	}{
		{name: "the relaunch runs before the native task pass"},
		{name: "the native task pass runs before the relaunch", passFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := pg.Worker(context.Background(), pg.ClassSupervise)
			pool := isolatedOutboxPool(t)
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			planning := func(key string) record.Issue {
				return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
					Tree: key, Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: key}
			}
			unfinished, stopped := "LEGION-1", "LEGION-2"
			relaunched := mustClaimToken(t, unfinished, claim.RolePlanner)
			stoppedPlanner := mustClaimToken(t, stopped, claim.RolePlanner)
			seedWorkflowTreeIn(t, st, "legion", planning(unfinished), supervise.Claim{
				Token: relaunched, Project: "legion", Tree: unfinished, Issue: unfinished, Role: claim.RolePlanner, Generation: 1,
				State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(),
				BootTokenHash: supervise.HashBootToken("the previous daemon's launch"), ServingGeneration: 1,
			})
			// A planner a stop left queued keeps its session and holds no task launch. The earlier release's stop
			// cleared its locator and process end and kept its session, and the in-place upgrade's import binds a task
			// launch only to an open, counted run the claim serves (convertTaskWorkflow, legacyTaskWorkflow.processes):
			// those runs come from step_starts, which holds step, retro and merge runs, so a planning planner has none.
			seedWorkflowTreeIn(t, st, "legion", planning(stopped), supervise.Claim{
				Token: stoppedPlanner, Project: "legion", Tree: stopped, Issue: stopped, Role: claim.RolePlanner,
				Generation: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(), Session: "ses_stopped",
			})
			// The previous daemon took each planner's task in Dispatch before it stopped.
			boards := map[string]*pacedLaunchDispatch{
				unfinished: launchReadyAtBoot(t, st, unfinished, claim.RolePlanner),
				stopped:    launchReadyAtBoot(t, st, stopped, claim.RolePlanner),
			}
			// The previous daemon reserved the unfinished planner's first task launch before it began the launch the
			// boot finds unfinished, as runSelectedTask reserves a launch before it starts the process.
			taken := boards[unfinished].snapshot.Attempts[0]
			if _, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: unfinished, Task: taken.TaskKey, Attempt: taken.ID, Launch: 1},
				taken.TeamRun, relaunched); err != nil {
				t.Fatalf("reserve the previous daemon's task launch of %s: %v", relaunched, err)
			}

			rt := fake.NewRuntime()
			sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
			sup.deps = supervise.Deps{
				Runtime: rt, Conns: fake.NewConns(), Store: st, Specs: custodyPlacementSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
				Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: api.DaemonAPIVersion(),
				RefreshGate:    supervise.NewRefreshGate(0),
				Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
				// The task custody gates production wires (daemon_supervision.go).
				TaskClaim: st.HasTaskClaim, TaskProcessHeld: st.TaskProcessHeld, TaskSessionOwed: st.TaskSessionOwed,
			}
			t.Cleanup(sup.stop)
			stored, err := sup.LiveClaims(ctx)
			if err != nil {
				t.Fatalf("read the live claims: %v", err)
			}
			restored, err := sup.restore(ctx, stored)
			if err != nil || len(restored) != 1 || restored[0] != relaunched {
				t.Fatalf("restore = %v, %v; want the planner's launch of %s restored as unfinished", restored, err, unfinished)
			}
			machine, _ := sup.Machine(relaunched)
			// The boot's relaunch is production's own: relaunchUnfinished runs launchUnfinished (boot_relaunch.go), which
			// recovers a claim that holds a task launch and relaunches only a claim it released to queued.
			s := &supervision{log: quietLogger(), supervisor: sup, runtime: rt}
			runner := &outbox{supervisor: sup}
			records := record.NewStore()
			w := &workflowRuntime{pool: pool, records: records, bootStore: st, dispatchProject: "LEGION", projectID: "legion",
				outbox: runner, log: quietLogger(), now: time.Now}
			w.outboxWake.Store(runner)
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, BootRelaunches: w.bootRelaunches},
				quietLogger(), workflowtest.Core)
			if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engine); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			if starts := startRowsOf(t, pool, unfinished); len(starts) != 0 {
				t.Errorf("the boot wrote the start rows %v for the planner of %s, whose launch its own relaunch takes up; want none", starts, unfinished)
			}
			if starts := startRowsOf(t, pool, stopped); len(starts) != 0 {
				t.Errorf("the boot wrote the start rows %v for the planner of %s, which a stop left queued; want none, since its task launch starts it", starts, stopped)
			}

			relaunch := func() {
				t.Helper()
				if refused := s.launchUnfinished(ctx, waitingLaunches(restored)); len(refused) != 0 {
					t.Fatalf("the boot's relaunch of the unfinished launches refused %v, want each taken up", refused)
				}
				testwait.Returns(t, "the relaunched planner's decisions in flight to end", machine.Wait)
				if !tc.passFirst {
					if state, _ := storedState(t, pool, relaunched); state != string(supervise.StateQueued) {
						t.Fatalf("the store holds the recovered claim %s, want it queued for the task pass to take up", state)
					}
				}
			}
			if !tc.passFirst {
				relaunch()
			}
			for _, key := range []string{unfinished, stopped} {
				if err := reconcileBootLaunch(ctx, w, boards[key], key); err != nil {
					t.Fatalf("the boot's native task pass for %s: %v", key, err)
				}
			}
			for _, token := range []claim.Token{relaunched, stoppedPlanner} {
				m, found := sup.Machine(token)
				if !found {
					t.Fatalf("after the native task pass the supervisor holds no machine of %s", token)
				}
				testwait.Returns(t, "the planner's decisions in flight to end", m.Wait)
			}
			if tc.passFirst {
				relaunch()
			}

			for _, token := range []claim.Token{relaunched, stoppedPlanner} {
				if launched := launchesOf(rt, token); len(launched) != 1 {
					t.Errorf("the boot asked the runtime for %d launches of %s, want one", len(launched), token)
				}
				m, _ := sup.Machine(token)
				c := m.Claim()
				if live := liveTaskLaunches(t, pool, token, c.Generation); live != 1 {
					t.Errorf("%s runs process generation %d under %d live task launches, want its one task launch", token, c.Generation, live)
				}
				if open := openTaskLaunches(t, pool, token); open != 1 {
					t.Errorf("%s holds %d unended task launches, want its one task launch", token, open)
				}
			}
			if starts := startRowsOf(t, pool, stopped); len(starts) != 0 {
				t.Errorf("the native task pass left the start rows %v for the stopped planner, want its task launch alone", starts)
			}
		})
	}
}

func TestABootQueuesARuleResumeForAReleaseStoppedArchitectAndNoneForTheOneItsRelaunchTakesUp(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	heldAtAcceptance := func(key string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: key, Title: key, Phase: phase.Held, Hold: &record.Hold{From: phase.Accepting, Reason: record.HoldTaskStopped},
			Generation: 1, Status: "in_progress", HandedOver: true, Rank: key}
	}
	unfinished, stopped := "LEGION-1", "LEGION-2"
	relaunched := mustClaimToken(t, unfinished, claim.RoleArchitect)
	seedWorkflowTreeIn(t, st, "legion", heldAtAcceptance(unfinished), supervise.Claim{
		Token: relaunched, Project: "legion", Tree: unfinished, Issue: unfinished, Role: claim.RoleArchitect, Generation: 1,
		State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(), ProjectReleaseStopped: true,
		BootTokenHash: supervise.HashBootToken("the previous daemon's launch"), ServingGeneration: 1,
	})
	seedWorkflowTreeIn(t, st, "legion", heldAtAcceptance(stopped), supervise.Claim{
		Token: mustClaimToken(t, stopped, claim.RoleArchitect), Project: "legion", Tree: stopped, Issue: stopped, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(), Session: "ses_stopped", ProjectReleaseStopped: true,
	})
	holdSlot(t, pool, unfinished, stopped)
	for _, issue := range []string{unfinished, stopped} {
		if starts := startRequestsOf(t, pool, issue); len(starts) != 0 {
			t.Fatalf("before boot %s has starts %+v", issue, starts)
		}
	}

	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	stored, err := sup.LiveClaims(ctx)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	restored, err := sup.restore(ctx, stored)
	if err != nil || len(restored) != 1 || restored[0] != relaunched {
		t.Fatalf("restore = %v, %v; want the architect's launch of %s restored as unfinished", restored, err, unfinished)
	}
	machine, _ := sup.Machine(relaunched)
	s := &supervision{log: quietLogger(), supervisor: sup}
	if outcome := s.releaseUnfinishedClaim(ctx, relaunched, machine); outcome != releaseQueued {
		t.Fatalf("the boot's release of the unfinished launch ended %v, want it released to queued for the boot's relaunch", outcome)
	}
	if state, _ := storedState(t, pool, relaunched); state != string(supervise.StateQueued) {
		t.Fatalf("the store holds the released claim %s, want it queued as the boot's fact reads it before the relaunch", state)
	}

	w := &workflowRuntime{}
	w.outboxWake.Store(&outbox{supervisor: sup})
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, BootRelaunches: w.bootRelaunches}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engine); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	if starts := startRequestsOf(t, pool, unfinished); len(starts) != 0 {
		t.Errorf("boot wrote %+v for %s, whose architect is owed a relaunch by the supervisor", starts, unfinished)
	}
	if starts := startRequestsOf(t, pool, stopped); len(starts) != 1 || !starts[0].RuleResume || starts[0].Role != claim.RoleArchitect {
		t.Errorf("boot wrote %+v for %s, want one rule-resume start for the release-stopped architect", starts, stopped)
	}
}

// launchReadyAtBoot records the previous daemon's take of issue's one task for role, and returns a Dispatch
// board that shows the attempt ready to launch.
func launchReadyAtBoot(t *testing.T, st *store.Store, issue string, role claim.Role) *pacedLaunchDispatch {
	t.Helper()
	const task, revision = "work", 6
	ctx := t.Context()
	take, err := st.ReserveTaskTake(ctx, issue, task, revision-1)
	if err != nil {
		t.Fatal(err)
	}
	attempt := uuid.NewString()
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	definition := dispatch.WorkflowTask{ID: task, Role: string(role), Type: "planning", Agent: string(role)}
	return &pacedLaunchDispatch{refuse: func(report.Binding) error { return nil }, snapshot: &dispatch.WorkflowSnapshot{
		Issue: issue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress", Revision: revision, Repository: new(liveRepo),
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan:      &dispatch.WorkflowPlan{ID: "selected", Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{definition}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: task, Key: task, Role: string(role), TeamRun: take.TeamRun, Attempt: attempt, ReadinessRevision: revision, LaunchReady: true},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: attempt, TaskKey: task, Task: task, Definition: definition, TeamRun: take.TeamRun, TeamProject: "LEGION", PlanID: "selected", Current: true},
		},
	}}
}

// reconcileBootLaunch runs the task roster's production reconcile of issue against board.
func reconcileBootLaunch(ctx context.Context, w *workflowRuntime, board *pacedLaunchDispatch, issue string) error {
	snapshot, err := board.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return err
	}
	w.dispatch = board
	return w.applyTaskSnapshot(ctx, snapshot, board, nil)
}

// liveTaskLaunches counts the unended task launches that bind token's process generation.
func liveTaskLaunches(t *testing.T, pool *store.Pool, token claim.Token, generation uint64) int {
	t.Helper()
	var live int
	if err := pool.QueryRow(context.Background(), `select count(*) from task_agent_launches
		where claim_token = $1 and process_generation = $2 and ended_at is null`, string(token), int64(generation)).Scan(&live); err != nil {
		t.Fatalf("read the live task launches of %s: %v", token, err)
	}
	return live
}

// openTaskLaunches counts the unended task launches of token at any process generation.
func openTaskLaunches(t *testing.T, pool *store.Pool, token claim.Token) int {
	t.Helper()
	var open int
	if err := pool.QueryRow(context.Background(), `select count(*) from task_agent_launches
		where claim_token = $1 and ended_at is null`, string(token)).Scan(&open); err != nil {
		t.Fatalf("read the unended task launches of %s: %v", token, err)
	}
	return open
}

func storedState(t *testing.T, pool *store.Pool, token claim.Token) (string, string) {
	t.Helper()
	var state, session string
	if err := pool.QueryRow(context.Background(), `select state, session from claims where token = $1`, string(token)).Scan(&state, &session); err != nil {
		t.Fatalf("read the stored claim %s: %v", token, err)
	}
	return state, session
}
