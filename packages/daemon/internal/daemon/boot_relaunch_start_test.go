package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
			seedWorkflowTreeIn(t, st, "legion", planning(stopped), supervise.Claim{
				Token: stoppedPlanner, Project: "legion", Tree: stopped, Issue: stopped, Role: claim.RolePlanner,
				Generation: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(), Session: "ses_stopped",
			})
			boards := map[string]*pacedLaunchDispatch{
				unfinished: launchReadyAtBoot(t, st, unfinished, claim.RolePlanner),
				stopped:    launchReadyAtBoot(t, st, stopped, claim.RolePlanner),
			}
			taken := boards[unfinished].snapshot.Attempts[0]
			reserved, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: unfinished, Task: taken.TaskKey, Attempt: taken.ID, Launch: 1},
				taken.TeamRun, relaunched)
			if err != nil {
				t.Fatalf("reserve the previous daemon's task launch of %s: %v", relaunched, err)
			}
			snapshot := *boards[unfinished].snapshot
			binding := taskLaunchBinding(snapshot, taken, snapshot.Tasks[0], reserved, taskAgentKey(snapshot, taken))
			if _, err := confirmTaskLaunch(ctx, boards[unfinished], reserved.TaskLaunch, binding); err != nil {
				t.Fatalf("confirm the previous daemon's task launch of %s in Dispatch: %v", relaunched, err)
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
				TaskClaim:      st.HasTaskClaim, TaskProcessHeld: st.TaskProcessHeld, TaskSessionOwed: st.TaskSessionOwed,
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
			s := &supervision{log: quietLogger(), supervisor: sup, runtime: rt}
			if _, err := s.recoverUnfinishedTaskProcess(ctx, machine, false); err != nil {
				t.Fatalf("recover the unfinished task launch of %s before the boot's fact: %v", relaunched, err)
			}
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
				launches, err := st.TaskClaimLaunches(ctx, token)
				if err != nil {
					t.Fatalf("read the unended task launches of %s: %v", token, err)
				}
				if len(launches) != 1 || launches[0].ProcessGeneration != c.Generation {
					t.Errorf("%s runs process generation %d under the unended task launches %+v, want its one task launch bound to it", token, c.Generation, launches)
				}
				if held, err := st.TaskProcessHeld(ctx, c); err != nil || !held {
					t.Errorf("the task launch of %s holds its process at generation %d, %v: %t, %v; want it held", token, c.Generation, c.Locator, held, err)
				}
			}
			for _, key := range []string{unfinished, stopped} {
				if starts := startRowsOf(t, pool, key); len(starts) != 0 {
					t.Errorf("the boot left the start rows %v for the planner of %s, want its task launch alone", starts, key)
				}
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

func reconcileBootLaunch(ctx context.Context, w *workflowRuntime, board *pacedLaunchDispatch, issue string) error {
	snapshot, err := board.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return err
	}
	w.dispatch = board
	return w.applyTaskSnapshot(ctx, snapshot, board, nil)
}

func storedState(t *testing.T, pool *store.Pool, token claim.Token) (string, string) {
	t.Helper()
	var state, session string
	if err := pool.QueryRow(context.Background(), `select state, session from claims where token = $1`, string(token)).Scan(&state, &session); err != nil {
		t.Fatalf("read the stored claim %s: %v", token, err)
	}
	return state, session
}

func TestAnImportedLaunchWhoseBootRelaunchIsDeclinedIsStartedByTheTaskPass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		bootBefore, queued bool
	}{
		{name: "imported between the boot's release and its relaunch"},
		{name: "imported between the boot's release and its relaunch, with a queued task", queued: true},
		{name: "imported by the boot before", bootBefore: true},
		{name: "imported by the boot before, with a queued task", bootBefore: true, queued: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const session, generation = "ses-implementer", 3
			p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull},
				func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
			p.sup.deps.TaskClaim, p.sup.deps.TaskProcessHeld, p.sup.deps.TaskSessionOwed = p.st.HasTaskClaim, p.st.TaskProcessHeld, p.st.TaskSessionOwed
			if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			left := supervise.Claim{Token: worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
				Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: generation,
				Session: session, SessionFile: "/sessions/implementer.jsonl", PluginContract: api.DaemonAPIVersion()}
			left.SessionRun.Backend, left.SessionRun.Role = runtime.BackendOmp, left.Role
			if _, err := p.st.PutClaim(p.ctx, left); err != nil {
				t.Fatal(err)
			}
			launch := claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: generation}
			proof := claim.TaskLaunchProof{TeamRun: p.dispatch.snapshot.Attempts[0].TeamRun, BindingID: "295aa217-de4a-4dcc-b399-bbfec8774b3b"}
			told, imported := proof.BindingID, store.ImportedTaskProcess{TaskLaunch: launch, TaskLaunchProof: proof,
				Claim: string(worker), Session: session, Generation: generation}
			if tc.queued {
				told, imported.DeliveryID = bootStoreQueuedDelivery, bootStoreQueuedDelivery
				if _, err := p.st.PutClaimAndDelivery(p.ctx, left, supervise.Delivery{ID: bootStoreQueuedDelivery,
					Task: "Build it as the earlier release asked.", Role: left.Role, Phase: phase.Implementing, Generation: 1, Entry: 7,
					PlanTask: "build", QueuedAt: time.Now().UTC().Add(-time.Minute)}); err != nil {
					t.Fatal(err)
				}
			}
			completeImport := func() {
				t.Helper()
				if _, err := p.st.Pool().Exec(p.ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
					values ($1, 'LEGION', $2, 1, '[]', '{}', '{}')`, custodyTestIssue, bootStoreImportID); err != nil {
					t.Fatal(err)
				}
				if err := store.CompleteTaskWorkflowImport(p.ctx, p.st.Pool(), custodyTestIssue, bootStoreImportID, []byte(`{}`),
					[]store.ImportedTaskProcess{imported}); err != nil {
					t.Fatal(err)
				}
				if row := p.launch(); row.Session != session || row.ProcessGeneration != 0 || row.ProcessLocator != nil || row.Claim != worker {
					t.Fatalf("the import recorded %+v, want session %s at generation 0 with no process", row, session)
				}
				p.dispatch.change(func() {
					p.dispatch.snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: generation, Session: session, BindingID: proof.BindingID,
						ReportWriteRoute: report.DurableWriteRoute, Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
							Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull, Revision: pacedLaunchHead}}}
				})
			}

			if tc.bootBefore {
				completeImport()
			}
			stored, found, err := p.st.ReadClaim(p.ctx, worker)
			if err != nil || !found {
				t.Fatalf("read the claim the previous daemon left: found %t, %v", found, err)
			}
			unfinished, err := p.sup.restore(p.ctx, []supervise.Claim{stored})
			if err != nil || len(unfinished) != 1 || unfinished[0] != worker {
				t.Fatalf("restore = %v, %v; want the launch of %s unfinished", unfinished, err, worker)
			}
			m, unpin, found, err := p.sup.MachineOf(p.ctx, worker)
			if err != nil || !found {
				t.Fatalf("load the worker: found %t, %v", found, err)
			}
			t.Cleanup(unpin)
			boot := &supervision{supervisor: p.sup, runtime: p.rt, log: quietLogger()}
			if tc.bootBefore {
				if refused := boot.launchUnfinished(p.ctx, waitingLaunches(unfinished)); len(refused) != 0 {
					t.Fatalf("the boot set the relaunches %v aside, want none", refused)
				}
			} else {
				if outcome := boot.releaseUnfinishedClaim(p.ctx, worker, m); outcome != releaseQueued {
					t.Fatalf("the boot's release ended %v, want it queued for the boot's relaunch", outcome)
				}
				completeImport()
				if err := m.Handle(p.ctx, supervise.RequestSpawn{Claim: worker, Unfinished: true}); err != nil {
					t.Fatalf("the boot's relaunch: %v", err)
				}
			}
			requireStarts := func(when string, want int) {
				t.Helper()
				if resumes, spawns := len(p.rt.CallsOf("Resume")), len(p.rt.CallsOf("Spawn")); resumes != want || spawns != 0 {
					t.Fatalf("%s the runtime made %d resumes and %d spawns, want %d resumes alone", when, resumes, spawns, want)
				}
			}
			requireStarts("after the declined boot relaunch", 0)

			p.deliverSettled()
			requireStarts("after the task pass", 1)
			conn := fake.NewConn()
			p.conns.Register(worker, conn)
			p.sayReady(worker, m)
			m.Wait()
			p.deliverSettled()
			m.Wait()
			if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != told {
				t.Fatalf("the resumed agent was sent %+v, want delivery %s once", prompts, told)
			}
			if err := m.Handle(p.ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: told}); err != nil {
				t.Fatal(err)
			}
			p.deliverSettled()
			m.Wait()
			requireStarts("after a pass over the running task", 1)
			if again := conn.Prompts(); len(again) != 1 {
				t.Fatalf("a pass over the running task sent %d prompts in all, want the one", len(again))
			}
			if row := p.launch(); row.TaskLaunch != launch || row.Session != session || row.ProcessGeneration != generation+1 ||
				row.ProcessLocator == nil || row.EndedAt != nil {
				t.Fatalf("the served launch is %+v, want launch %d in session %s bound to generation %d", row, generation, session, generation+1)
			}
		})
	}
}

type importingLaunchDispatch struct {
	*pacedLaunchDispatch
	dispatch.RunReports
	sealed map[uint64]bool
}

func newImportingLaunchDispatch(d *pacedLaunchDispatch) importingLaunchDispatch {
	return importingLaunchDispatch{pacedLaunchDispatch: d, sealed: make(map[uint64]bool)}
}

func (d importingLaunchDispatch) ImportTaskWorkflow(_ context.Context, _ string, body json.RawMessage) (dispatch.TaskWorkflowImportReceipt, error) {
	var input dispatch.TaskWorkflowImport
	if err := json.Unmarshal(body, &input); err != nil {
		return dispatch.TaskWorkflowImportReceipt{}, err
	}
	if input.Plan == nil || len(input.Attempts) != 1 {
		return dispatch.TaskWorkflowImportReceipt{}, fmt.Errorf("the import sent %s, want a plan and one attempt", body)
	}
	d.change(func() {
		held := &d.snapshot.Attempts[0]
		held.Task, held.PlanID = input.Attempts[0].Task, input.Plan.ID
		for _, sent := range input.Attempts[0].Launches {
			launch := sent.WorkflowLaunch
			launch.BindingID, launch.ReportWriteRoute = sent.BindingID, report.DurableWriteRoute
			held.Launches = append(held.Launches, launch)
		}
	})
	return dispatch.TaskWorkflowImportReceipt{ID: input.ID, Plan: input.Plan.ID}, nil
}

func (d importingLaunchDispatch) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, sent report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	held, latest := d.snapshot.Attempts[0].Launches, dispatch.WorkflowLaunch{Retired: true}
	if len(held) != 0 {
		latest = held[len(held)-1]
	}
	stale := number < latest.Number || number == latest.Number && (latest.Retired || latest.Session != "") ||
		number > latest.Number && (!latest.Retired || d.sealed[number])
	for passed := latest.Number + 1; passed < number; passed++ {
		stale = stale || !d.sealed[passed]
	}
	d.mu.Unlock()
	for _, l := range held {
		if !l.Retired && l.Number == number && l.BindingID == sent.BindingID && (sent.Session == "" || l.Session == sent.Session) &&
			l.Placement.Repository == sent.Repository {
			return report.Confirmation{ReportWriteRoute: l.ReportWriteRoute, Placement: l.Placement}, nil
		}
	}
	if stale {
		return report.Confirmation{}, staleLaunch
	}
	return d.pacedLaunchDispatch.ConfirmTaskLaunch(ctx, issue, attempt, number, sent)
}

func (d importingLaunchDispatch) retire(number uint64, downgrade bool) (report.Retirement, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	attempt := &d.snapshot.Attempts[0]
	launches := slices.Clone(attempt.Launches)
	at := slices.IndexFunc(launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == number })
	if at < 0 && downgrade {
		d.sealed[number] = true
		return report.Retirement{Retired: true}, nil
	}
	if at < 0 {
		return report.Retirement{}, launchNotHeld
	}
	if standing := attempt.Report; !launches[at].Retired && standing != nil && standing.Launch == number && (!downgrade || standing.Status == report.Accepted) {
		return report.Retirement{Receipt: standing}, nil
	}
	launches[at].Retired = true
	attempt.Launches = launches
	return report.Retirement{Retired: downgrade}, nil
}

func (d importingLaunchDispatch) RetireReportLaunch(_ context.Context, _, _ string, number uint64) (report.Retirement, error) {
	return d.retire(number, false)
}

func (d importingLaunchDispatch) SealReportLaunch(_ context.Context, _, _ string, number uint64) (report.Retirement, error) {
	return d.retire(number, true)
}

func (d importingLaunchDispatch) EndTaskCheckoutMismatch(_ context.Context, launch claim.TaskLaunch, _ claim.TaskLaunchProof) (report.Retirement, error) {
	d.mu.Lock()
	bound := slices.ContainsFunc(d.snapshot.Attempts[0].Launches, func(l dispatch.WorkflowLaunch) bool {
		return l.Number == launch.Launch && l.Session != ""
	})
	d.mu.Unlock()
	if bound {
		return report.Retirement{}, staleLaunch
	}
	return d.retire(launch.Launch, false)
}

type importedBehindRelaunch struct {
	*pacedLaunchRig
	worker   claim.Token
	attempt  string
	importer *workflowRuntime
}

func newImportedBehindRelaunch(t *testing.T, tree, session string, generation uint64, change ...func(*supervise.Claim)) *importedBehindRelaunch {
	t.Helper()
	attempt := workflow.StepID(custodyTestIssue, 1, record.StepPlace{Task: "build", Kind: "step", Place: 1}, 0)
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo},
		func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].ID, s.Tasks[0].Attempt = attempt, attempt })
	client := newImportingLaunchDispatch(p.dispatch)
	p.w.dispatch = client
	p.sup.deps.TaskClaim, p.sup.deps.TaskProcessHeld, p.sup.deps.TaskSessionOwed = p.st.HasTaskClaim, p.st.TaskProcessHeld, p.st.TaskSessionOwed
	if tree != custodyTestIssue {
		if _, err := p.st.Pool().Exec(p.ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, 'LEGION', $1, 'Own the tree', 'implementing', 1, 'in_progress', 'B', 1)`, tree); err != nil {
			t.Fatal(err)
		}
		if _, err := p.st.Pool().Exec(p.ctx, `update issues set tree = $1, parent = $1 where key = $2`, tree, custodyTestIssue); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, tree, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	p.rt.ScriptPodRepository(worker, pacedLaunchRepo)
	left := supervise.Claim{Token: worker, Project: p.project, Tree: tree, Issue: custodyTestIssue,
		Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: generation, ServingGeneration: 1,
		Session: session, SessionFile: "/sessions/implementer.jsonl", PluginContract: api.DaemonAPIVersion()}
	left.SessionRun.Backend, left.SessionRun.Role = runtime.BackendOmp, left.Role
	for _, edit := range change {
		edit(&left)
	}
	queued := left.Pending
	left.Pending = nil
	if _, err := p.st.PutClaim(p.ctx, left); err != nil {
		t.Fatal(err)
	}
	if queued != nil {
		if _, err := p.st.PutClaimAndDelivery(p.ctx, left, *queued); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.st.Pool().Exec(p.ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		select $1::text, 'LEGION', $2::uuid, 1, $3::jsonb, $4::jsonb || jsonb_build_object('claims', jsonb_agg(jsonb_build_object(
			'token', c.token, 'session', c.session, 'generation', c.generation, 'state', c.state, 'locator', c.locator, 'role', c.role,
			'serving_generation', c.serving_generation, 'served_entry', c.served_entry, 'role_entries', c.role_entries,
			'ended_at', c.process_ended_at, 'ended_generation', c.process_ended_generation)), 'deliveries', coalesce(jsonb_agg(jsonb_build_object(
			'claim_token', d.claim_token, 'delivery_id', d.delivery_id, 'generation', d.generation, 'entry', d.entry, 'role', d.role,
			'plan_task', d.plan_task, 'queued_at', d.queued_at)) filter (where d.delivery_id is not null), '[]'))
		from claims c left join pending_task_deliveries d on d.claim_token = c.token where c.issue = $1::text`, custodyTestIssue, bootStoreImportID,
		`[{"id":"build","block_id":"build","role":"implementer","type":"implementation","generation":1,"legacy_task":"build","legacy_place":1,"needs":[]}]`,
		fmt.Sprintf(`{"issue":{"github_repo":%q},
			"tasks":[{"task":"build","block_id":"build","generation":1,"state":"running","running_kind":"step","position":1,"branch":%q}],
			"phases":[{"role":"implementer","claim":%q,"entry":1,"step_task":"build","step_place":1,"entry_raised_at":"2026-12-27T23:00:00Z"}]}`,
			pacedLaunchRepo, claim.IssueBranch(custodyTestIssue), worker)); err != nil {
		t.Fatal(err)
	}
	return &importedBehindRelaunch{pacedLaunchRig: p, worker: worker, attempt: attempt,
		importer: &workflowRuntime{pool: p.st.Pool(), dispatch: client, engine: new(workflow.Engine)}}
}

func (p *importedBehindRelaunch) importWorkflow() error {
	return p.importer.prepareTaskWorkflow(p.ctx, custodyTestIssue)
}

func (p *importedBehindRelaunch) relaunch() *supervise.Machine {
	p.t.Helper()
	stored, found, err := p.st.ReadClaim(p.ctx, p.worker)
	if err != nil || !found {
		p.t.Fatalf("read the claim the previous daemon left: found %t, %v", found, err)
	}
	unfinished, err := p.sup.restore(p.ctx, []supervise.Claim{stored})
	if err != nil || len(unfinished) != 1 || unfinished[0] != p.worker {
		p.t.Fatalf("restore = %v, %v; want the launch of %s unfinished", unfinished, err, p.worker)
	}
	m, unpin, found, err := p.sup.MachineOf(p.ctx, p.worker)
	if err != nil || !found {
		p.t.Fatalf("load the worker: found %t, %v", found, err)
	}
	p.t.Cleanup(unpin)
	boot := &supervision{supervisor: p.sup, runtime: p.rt, log: quietLogger()}
	if outcome := boot.releaseUnfinishedClaim(p.ctx, p.worker, m); outcome != releaseQueued {
		p.t.Fatalf("the boot's release ended %v, want it queued for the boot's relaunch", outcome)
	}
	if err := m.Handle(p.ctx, supervise.RequestSpawn{Claim: p.worker, Unfinished: true}); err != nil {
		p.t.Fatalf("the boot's relaunch: %v", err)
	}
	m.Wait()
	return m
}

func (p *importedBehindRelaunch) launched() store.SavedTaskLaunch {
	p.t.Helper()
	launch, found, err := p.st.LatestTaskLaunch(p.ctx, custodyTestIssue, "build", p.attempt)
	if err != nil || !found {
		p.t.Fatalf("read the imported launch: found %t, %v", found, err)
	}
	return launch
}

func TestALaunchImportedBehindItsBootRelaunchGivesTheResumedAgentItsTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		inFlight bool
	}{
		{name: "imported after the relaunch"},
		{name: "imported after the relaunch passed its gate and before it started", inFlight: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const session, generation = "ses-implementer", 3
			p := newImportedBehindRelaunch(t, custodyTestIssue, session, generation)
			worker, launched := p.worker, p.launched
			if tc.inFlight {
				p.sup.deps.RetireBoundReports = func(context.Context, supervise.Claim) (supervise.ReportRetirement, error) {
					return supervise.ReportRetirement{}, p.importWorkflow()
				}
			}
			m := p.relaunch()
			if !tc.inFlight {
				if err := p.importWorkflow(); err != nil {
					t.Fatalf("import the task workflow: %v", err)
				}
			}
			imported := launched()
			if imported.Claim != worker || imported.Launch != generation || imported.Session != session ||
				imported.ProcessGeneration != 0 || imported.ProcessLocator != nil {
				t.Fatalf("the import recorded %+v, want session %s at generation 0 with no process", imported, session)
			}
			if c := m.Claim(); c.Generation != generation+1 || c.Session != session || c.Locator == nil {
				t.Fatalf("the boot's relaunch left %+v, want session %s running at generation %d", c, session, generation+1)
			}

			conn := fake.NewConn()
			p.conns.Register(worker, conn)
			p.sayReady(worker, m)
			m.Wait()
			p.deliverSettled()
			m.Wait()
			if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != imported.BindingID {
				t.Fatalf("the resumed agent was sent %+v, want delivery %s once", prompts, imported.BindingID)
			}
			if err := m.Handle(p.ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: imported.BindingID}); err != nil {
				t.Fatal(err)
			}
			p.deliverSettled()
			m.Wait()
			if again := conn.Prompts(); len(again) != 1 {
				t.Fatalf("a pass over the running task sent %d prompts in all, want the one", len(again))
			}
			if resumes, spawns := len(p.rt.CallsOf("Resume")), len(p.rt.CallsOf("Spawn")); resumes != 1 || spawns != 0 {
				t.Fatalf("the runtime made %d resumes and %d spawns, want the boot's one resume alone", resumes, spawns)
			}
			if row := launched(); row.TaskLaunch != imported.TaskLaunch || row.Session != session || row.ProcessGeneration != generation+1 ||
				row.ProcessLocator == nil || row.EndedAt != nil {
				t.Fatalf("the served launch is %+v, want launch %d in session %s bound to generation %d", row, generation, session, generation+1)
			}
		})
	}
}

func TestALaunchImportedAfterItsBootRelaunchLostTheSessionPassesItsTaskToTheAgentThatRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tree                                              string
		starting, cleared, queued, turns, sent, acked, reported bool
		resultFirst                                             bool
	}{
		{name: "in an issue that is its own tree", tree: custodyTestIssue},
		{name: "in an issue of another issue's tree", tree: "LEGION-208"},
		{name: "with a pass while the agent starts", tree: "LEGION-208", starting: true},
		{name: "with the launch's generation cleared during the relaunch", tree: "LEGION-208", cleared: true},
		{name: "with a queued task and a pass while the agent starts", tree: custodyTestIssue, starting: true, queued: true},
		{name: "with a queued task whose turn the pass finds running", tree: custodyTestIssue, queued: true, turns: true},
		{name: "with a queued task whose turn the pass finds running and whose result comes first", tree: custodyTestIssue, queued: true, turns: true, resultFirst: true},
		{name: "with a queued task whose send the pass finds unanswered", tree: custodyTestIssue, queued: true, turns: true, sent: true},
		{name: "with a queued task that the pass finds before its turn", tree: custodyTestIssue, queued: true, turns: true, acked: true},
		{name: "with a queued task that is reported in its turn", tree: custodyTestIssue, queued: true, turns: true, reported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const lost, session, generation = "ses-earlier", "ses-implementer", 3
			p := newImportedBehindRelaunch(t, tc.tree, lost, generation, func(c *supervise.Claim) {
				if tc.queued {
					c.Pending = &supervise.Delivery{ID: bootStoreQueuedDelivery, Task: "Build it as the earlier release asked.", Role: c.Role,
						Phase: phase.Implementing, Generation: 1, Entry: 1, PlanTask: "build", QueuedAt: time.Now().UTC().Add(-time.Minute)}
				}
			})
			p.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
			if tc.cleared {
				p.rt.OnResume = func(context.Context) error {
					if err := p.importWorkflow(); err != nil {
						return err
					}
					followed, err := p.st.FollowTaskSession(p.ctx, p.launched())
					if err != nil {
						return err
					}
					return p.st.ClearUnstartedTaskProcess(p.ctx, followed, generation+1)
				}
			}
			m := p.relaunch()
			if !tc.cleared {
				if err := p.importWorkflow(); err != nil {
					t.Fatalf("import the task workflow: %v", err)
				}
			}
			imported := p.launched()
			if imported.Launch != generation || imported.Session != lost || imported.ProcessGeneration != 0 ||
				imported.ProcessLocator != nil || imported.EndedAt != nil {
				t.Fatalf("the import recorded %+v, want session %s at generation 0 with no process", imported, lost)
			}
			running := m.Claim()
			if running.Generation != generation+1 || running.Session != "" || running.Abandoned.Session != lost || running.Locator == nil {
				t.Fatalf("the boot's relaunch left %+v, want session %s given up and a process at generation %d", running, lost, generation+1)
			}
			stops := len(p.rt.CallsOf("Stop"))

			held := newGatedPrompt()
			conn := held.Conn
			if tc.sent {
				p.conns.Register(p.worker, held)
			} else {
				p.conns.Register(p.worker, conn)
			}
			if tc.starting {
				p.deliverSettled()
				m.Wait()
			}
			p.sayReady(p.worker, m)
			if tc.sent {
				testwait.Receive(t, "the send of the queued task", held.entered)
				p.deliverSettled()
				close(held.release)
			}
			m.Wait()
			if tc.acked {
				p.deliverSettled()
				m.Wait()
			}
			if tc.turns {
				if err := m.Handle(p.ctx, supervise.StreamTurnStart{Claim: p.worker, DeliveryID: bootStoreQueuedDelivery}); err != nil {
					t.Fatal(err)
				}
				p.deliverSettled()
				m.Wait()
				if c := m.Claim(); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ID != bootStoreQueuedDelivery {
					t.Fatalf("the pass left the agent in its turn %+v, want it working on delivery %s", c, bootStoreQueuedDelivery)
				}
				if bound := p.launched(); bound.Launch != generation+1 || bound.ProcessGeneration != running.Generation {
					t.Fatalf("the launch of the agent in its turn is %+v, want launch %d bound to its process %d", bound, generation+1, running.Generation)
				}
				asked := conn
				conn = fake.NewConn()
				p.conns.Register(p.worker, conn)
				var idles *atomic.Int64
				if !tc.reported {
					p.w.life = p.ctx
					idles = countIdleReports(p.sup, p.w)
				}
				ends := []supervise.Event{
					supervise.StreamTurnEnd{Claim: p.worker},
					supervise.StreamPromptResult{Claim: p.worker, DeliveryID: bootStoreQueuedDelivery, AgentInvoked: true},
				}
				if tc.resultFirst {
					slices.Reverse(ends)
				}
				for _, ended := range ends {
					if err := m.Handle(p.ctx, ended); err != nil {
						t.Fatal(err)
					}
				}
				if !tc.reported {
					testwait.Receive(t, "the pass that the end of the queued task wakes", p.applied)
					if n := idles.Load(); n != 1 {
						t.Fatalf("the end of the queued task reported the claim idle %d times, want once", n)
					}
					p.sup.OnDurableState(nil)
				}
				m.Wait()
				if prompts := asked.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != bootStoreQueuedDelivery {
					t.Fatalf("the agent in its turn was sent %+v, want delivery %s alone", prompts, bootStoreQueuedDelivery)
				}
			}
			if tc.reported {
				p.dispatch.change(func() { p.dispatch.snapshot.Attempts[0].Report = &report.Receipt{ID: "report"} })
				p.deliverSettled()
				m.Wait()
				if prompts := conn.Prompts(); len(prompts) != 0 {
					t.Fatalf("the agent whose task is reported was sent %+v, want nothing", prompts)
				}
				return
			}
			if !tc.turns {
				p.deliverSettled()
				m.Wait()
			}
			served := p.launched()
			if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != served.BindingID || served.BindingID == imported.BindingID {
				t.Fatalf("the agent that runs was sent %+v, want delivery %s of a launch after %s once", prompts, served.BindingID, imported.BindingID)
			}
			if err := m.Handle(p.ctx, supervise.StreamTurnStart{Claim: p.worker, DeliveryID: served.BindingID}); err != nil {
				t.Fatal(err)
			}
			p.deliverSettled()
			m.Wait()
			if again := conn.Prompts(); len(again) != 1 {
				t.Fatalf("a pass over the running task sent %d prompts in all, want the one", len(again))
			}
			if ended, err := p.st.ReadTaskLaunch(p.ctx, imported.TaskLaunch, imported.TeamRun); err != nil || ended.EndedAt == nil || ended.Session != lost {
				t.Fatalf("the launch of the lost session is %+v, %v; want it ended in session %s", ended, err, lost)
			}
			if served = p.launched(); served.Launch != generation+1 || served.Session != session || served.ProcessGeneration != running.Generation ||
				served.ProcessLocator == nil || served.ProcessLocator.Incarnation != running.Locator.Incarnation || served.EndedAt != nil {
				t.Fatalf("the served launch is %+v, want launch %d in session %s bound to process %s", served, generation+1, session, running.Locator.Incarnation)
			}
			snapshot, err := p.dispatch.WorkflowSnapshot(p.ctx, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			if launches := snapshot.Attempts[0].Launches; len(launches) != 2 || !launches[0].Retired || launches[1].Retired || launches[1].Session != session {
				t.Fatalf("Dispatch holds launches %+v, want launch %d retired and the next one in session %s", launches, generation, session)
			}
			if resumes, spawns, stopped := len(p.rt.CallsOf("Resume")), len(p.rt.CallsOf("Spawn")), len(p.rt.CallsOf("Stop"))-stops; resumes != 1 || spawns != 1 || stopped != 0 {
				t.Fatalf("the runtime made %d resumes, %d spawns and %d stops, want the boot's one resume and the one spawn after it", resumes, spawns, stopped)
			}
		})
	}
}

func newLaunchThatDispatchNeverGot(t *testing.T) (*importedBehindRelaunch, *supervise.Machine, store.SavedTaskLaunch) {
	t.Helper()
	const imported = 3
	p := newImportedBehindRelaunch(t, custodyTestIssue, "ses-earlier", imported, func(c *supervise.Claim) {
		c.Pending = &supervise.Delivery{ID: bootStoreQueuedDelivery, Task: "Build it as the earlier release asked.", Role: c.Role,
			Phase: phase.Implementing, Generation: 1, Entry: 1, PlanTask: "build", QueuedAt: time.Now().UTC().Add(-time.Minute)}
	})
	p.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	m := p.relaunch()
	if err := p.importWorkflow(); err != nil {
		t.Fatalf("import the task workflow: %v", err)
	}
	p.conns.Register(p.worker, fake.NewConn())
	p.sayReady(p.worker, m)
	m.Wait()
	if err := m.Handle(p.ctx, supervise.StreamTurnStart{Claim: p.worker, DeliveryID: bootStoreQueuedDelivery}); err != nil {
		t.Fatal(err)
	}
	p.deliverSettled()
	m.Wait()
	running := m.Claim()
	if running.State != supervise.StateWorking || running.Locator == nil {
		t.Fatalf("the pass left the agent in its turn %+v, want it working in its process", running)
	}
	if err := p.rt.Stop(p.ctx, *running.Locator); err != nil {
		t.Fatal(err)
	}
	gone := runtime.Observation{Locator: *running.Locator, Kind: runtime.Gone, At: time.Now()}
	if err := m.Handle(p.ctx, supervise.RuntimeObservation{Observation: gone}); err != nil {
		t.Fatal(err)
	}
	m.Wait()
	unknown := p.launched()
	if unknown.Launch != imported+1 || unknown.ProcessGeneration != running.Generation || unknown.EndedAt != nil {
		t.Fatalf("the launch of the process that ended in its turn is %+v, want launch %d bound to generation %d", unknown, imported+1, running.Generation)
	}
	if launches := p.held(); len(launches) != 1 || launches[0].Number != imported || !launches[0].Retired {
		t.Fatalf("Dispatch holds launches %+v, want launch %d alone, retired", launches, imported)
	}
	return p, m, unknown
}

func (p *importedBehindRelaunch) held() []dispatch.WorkflowLaunch {
	p.t.Helper()
	snapshot, err := p.dispatch.WorkflowSnapshot(p.ctx, custodyTestIssue)
	if err != nil {
		p.t.Fatal(err)
	}
	return snapshot.Attempts[0].Launches
}

func (p *importedBehindRelaunch) reserveAfter(ended store.SavedTaskLaunch) store.SavedTaskLaunch {
	p.t.Helper()
	next := ended.TaskLaunch
	next.Launch++
	reserved, err := p.st.ReserveTaskLaunch(p.ctx, next, ended.TeamRun, p.worker)
	if err != nil {
		p.t.Fatalf("reserve launch %d: %v", next.Launch, err)
	}
	return reserved
}

func (p *importedBehindRelaunch) confirmLate(launch store.SavedTaskLaunch) {
	p.dispatch.change(func() {
		attempt := &p.dispatch.snapshot.Attempts[0]
		attempt.Launches = append(slices.Clone(attempt.Launches), dispatch.WorkflowLaunch{Number: launch.Launch, BindingID: launch.BindingID,
			Session: "ses-implementer", Placement: attempt.Launches[0].Placement, ReportWriteRoute: report.DurableWriteRoute})
	})
}

func TestATaskStartsAgainAfterLaunchesThatDispatchNeverGotOrGotLate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		reserved, ended bool
		late            uint64
		want            uint64
	}{
		{name: "one whose process ended in its turn", want: 5},
		{name: "one before a launch that an earlier daemon reserved", reserved: true, want: 5},
		{name: "two in a row, the later one with no process", reserved: true, ended: true, want: 6},
		{name: "one that Dispatch confirmed after the daemon reserved the next", reserved: true, late: 4, want: 5},
		{name: "two in a row, the later one with no process and confirmed late", reserved: true, ended: true, late: 5, want: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, m, unknown := newLaunchThatDispatchNeverGot(t)
			if tc.reserved {
				if err := p.st.RecordTaskProcessExit(p.ctx, unknown); err != nil {
					t.Fatal(err)
				}
				next := p.reserveAfter(unknown)
				if tc.ended {
					if err := p.st.EndUnstartedTaskLaunch(p.ctx, next); err != nil {
						t.Fatal(err)
					}
				}
				switch tc.late {
				case unknown.Launch:
					p.confirmLate(unknown)
				case next.Launch:
					p.w.dispatch.(importingLaunchDispatch).sealed[unknown.Launch] = true
					p.confirmLate(next)
				}
				p.restartFrom(m.Claim())
				restarted, unpin, found, err := p.sup.MachineOf(p.ctx, p.worker)
				if err != nil || !found {
					t.Fatalf("load the worker: found %t, %v", found, err)
				}
				t.Cleanup(unpin)
				m = restarted
			}
			ended := m.Claim().Generation
			p.deliverSettled()
			m.Wait()
			if c := m.Claim(); c.Locator == nil || c.Generation == ended {
				t.Fatalf("the pass started no process after generation %d; Dispatch holds launches %+v, and the daemon logged:\n%s", ended, p.held(), p.logs.String())
			}
			conn := fake.NewConn()
			p.conns.Register(p.worker, conn)
			p.sayReady(p.worker, m)
			m.Wait()
			p.deliverSettled()
			m.Wait()
			told := conn.Prompts()
			if len(told) != 1 {
				t.Fatalf("the agent of the new process was first sent %+v, want the notice of its relaunch", told)
			}
			for _, ev := range []supervise.Event{
				supervise.StreamTurnStart{Claim: p.worker, DeliveryID: told[0].DeliveryID},
				supervise.StreamTurnEnd{Claim: p.worker},
				supervise.StreamPromptResult{Claim: p.worker, DeliveryID: told[0].DeliveryID, AgentInvoked: true},
			} {
				if err := m.Handle(p.ctx, ev); err != nil {
					t.Fatal(err)
				}
			}
			m.Wait()
			p.deliverSettled()
			m.Wait()
			served := p.launched()
			if served.Launch != tc.want || served.ProcessGeneration != m.Claim().Generation || served.EndedAt != nil {
				t.Fatalf("the served launch is %+v, want launch %d bound to generation %d", served, tc.want, m.Claim().Generation)
			}
			if prompts := conn.Prompts(); len(prompts) != 2 || prompts[1].DeliveryID != served.BindingID {
				t.Fatalf("the agent was sent %+v, want delivery %s once after the notice", prompts, served.BindingID)
			}
			launches := p.held()
			last := launches[len(launches)-1]
			if last.Number != tc.want || last.Retired || last.Session != served.Session ||
				slices.ContainsFunc(launches[:len(launches)-1], func(l dispatch.WorkflowLaunch) bool { return !l.Retired }) {
				t.Fatalf("Dispatch holds launches %+v, want launch %d in session %s after retired ones", launches, tc.want, served.Session)
			}
		})
	}
}

func TestAnOldReadLeavesALaunchWithItsReportInDispatch(t *testing.T) {
	t.Parallel()
	p, m, reported := newLaunchThatDispatchNeverGot(t)
	if err := p.st.RecordTaskProcessExit(p.ctx, reported); err != nil {
		t.Fatal(err)
	}
	next := p.reserveAfter(reported)
	old, err := p.dispatch.WorkflowSnapshot(p.ctx, custodyTestIssue)
	if err != nil {
		t.Fatal(err)
	}
	p.confirmLate(reported)
	p.dispatch.change(func() {
		p.dispatch.snapshot.Attempts[0].Report = &report.Receipt{ID: "report", Launch: reported.Launch, Status: report.Applied}
	})
	ended := m.Claim().Generation
	p.w.life = p.ctx
	if err := p.w.launchSelectedTask(p.ctx, old, old.Tasks[0]); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the new read that a standing report asks for", p.applied)
	m.Wait()
	if launches := p.held(); len(launches) != 2 || launches[1].Number != reported.Launch || launches[1].Retired {
		t.Fatalf("Dispatch holds launches %+v, want launch %d with its report and not retired", launches, reported.Launch)
	}
	if c, launch := m.Claim(), p.launched(); c.Generation != ended || launch.TaskLaunch != next.TaskLaunch || launch.ProcessGeneration != 0 {
		t.Fatalf("the pass over the old read left claim %+v and launch %+v, want launch %d with no process", c, launch, next.Launch)
	}
}

type unroutedRetirementDispatch struct{ importingLaunchDispatch }

func (d unroutedRetirementDispatch) RetireReportLaunch(context.Context, string, string, uint64) (report.Retirement, error) {
	return report.Retirement{}, unknownLaunch
}

func TestANotFoundOfAnotherKindSealsNoLaunch(t *testing.T) {
	t.Parallel()
	for name, reserved := range map[string]bool{"the ended launch": false, "a launch before the reserved one": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, m, unknown := newLaunchThatDispatchNeverGot(t)
			client := p.w.dispatch.(importingLaunchDispatch)
			p.w.dispatch = unroutedRetirementDispatch{client}
			want := unknown.TaskLaunch
			if reserved {
				if err := p.st.RecordTaskProcessExit(p.ctx, unknown); err != nil {
					t.Fatal(err)
				}
				want = p.reserveAfter(unknown).TaskLaunch
			}
			ended := m.Claim().Generation
			err := p.deliver()
			m.Wait()
			if !reserved && !dispatch.Missing(err) || reserved && err != nil {
				t.Fatalf("the pass ended with %v", err)
			}
			if refusals := loggedLines(t, p.logs.String(), "Dispatch refused a task launch"); reserved &&
				(len(refusals) != 1 || refusals[0]["launch"] != float64(unknown.Launch)) {
				t.Fatalf("the log names the refusals %+v, want one, of launch %d", refusals, unknown.Launch)
			}
			if c, launch := m.Claim(), p.launched(); len(client.sealed) != 0 || c.Generation != ended || launch.TaskLaunch != want {
				t.Fatalf("the pass sealed %v and left claim %+v and launch %+v, want nothing sealed and launch %d with no new process",
					client.sealed, c, launch, want.Launch)
			}
		})
	}
}

func TestAnImportedQueuedLaunchStartsOnceItsProcessExitedUnlessAPersonStoppedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		stopped, missing bool
	}{
		{name: "its process exited in the pod that lives"},
		{name: "a person stopped its worker", stopped: true},
		{name: "its commit is missing at the first start", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const session, generation = "ses-implementer", 3
			p := newImportedBehindRelaunch(t, custodyTestIssue, session, generation, func(c *supervise.Claim) {
				c.State = supervise.StateQueued
				if tc.stopped {
					c.StoppedStartRow = -1
				}
			})
			search := &launchSearches{Runtime: p.rt}
			search.standing.Store(true)
			p.sup.deps.Runtime = search
			p.rt.ScriptProbeOf(p.worker, fake.ProbeResult{Kind: runtime.Gone})
			if err := p.importWorkflow(); err != nil {
				t.Fatalf("import the task workflow: %v", err)
			}
			imported := p.launched()
			if imported.Session != session || imported.ProcessGeneration != 0 || imported.ProcessLocator != nil {
				t.Fatalf("the import recorded %+v, want session %s at generation 0 with no process", imported, session)
			}
			specs := &unfetchedCommitSpecs{}
			if tc.missing {
				p.sup.deps.Specs = specs
			}
			m, unpin, found, err := p.sup.MachineOf(p.ctx, p.worker)
			if err != nil || !found {
				t.Fatalf("load the worker: found %t, %v", found, err)
			}
			t.Cleanup(unpin)

			served := uint64(generation + 1)
			if tc.missing {
				p.dispatch.change(func() {
					p.dispatch.snapshot.Attempts[0].Definition.PullRequest = pacedLaunchPull
					p.dispatch.snapshot.PullRequests = openPullAt(pacedLaunchHead)
					saved := &p.dispatch.snapshot.Attempts[0].Launches[0]
					place := *saved.Placement
					place.PullRequest, place.Revision = pacedLaunchPull, pacedLaunchHead
					saved.Placement = &place
				})
				p.deliverSettled()
				if row := p.launched(); row.EndedAt != nil || row.Session != session {
					t.Fatalf("the start that lacked its commit left launch %+v, want it open in session %s", row, session)
				}
				specs.fetched.Store(true)
				p.nextPacedRead(p.dispatch.asked())
				served++
			} else {
				p.deliverSettled()
			}
			m.Wait()
			if tc.stopped {
				p.deliverSettled()
				if starts := len(p.rt.CallsOf("Resume")) + len(p.rt.CallsOf("Spawn")); starts != 0 || !reflect.DeepEqual(p.launched(), imported) {
					t.Fatalf("the passes over the stopped worker made %d starts and left %+v, want none and %+v", starts, p.launched(), imported)
				}
				return
			}
			conn := fake.NewConn()
			p.conns.Register(p.worker, conn)
			p.sayReady(p.worker, m)
			m.Wait()
			p.deliverSettled()
			m.Wait()
			if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != imported.BindingID {
				t.Fatalf("the resumed agent was sent %+v, want delivery %s once", prompts, imported.BindingID)
			}
			if resumes, spawns := len(p.rt.CallsOf("Resume")), len(p.rt.CallsOf("Spawn")); resumes != 1 || spawns != 0 {
				t.Fatalf("the runtime made %d resumes and %d spawns, want one resume alone", resumes, spawns)
			}
			if row := p.launched(); row.TaskLaunch != imported.TaskLaunch || row.Session != session || row.ProcessGeneration != served || row.EndedAt != nil {
				t.Fatalf("the served launch is %+v, want launch %d in session %s bound to generation %d", row, imported.Launch, session, served)
			}
		})
	}
}

func TestAnImportedTaskWithARefusedResumeRestartsInItsSavedSession(t *testing.T) {
	t.Parallel()
	const session, generation = "ses-implementer", 3
	p := newImportedBehindRelaunch(t, custodyTestIssue, session, generation, func(c *supervise.Claim) {
		c.State = supervise.StateQueued
	})
	search := &launchSearches{Runtime: p.rt}
	p.sup.deps.Runtime = search
	if err := p.importWorkflow(); err != nil {
		t.Fatal(err)
	}
	imported := p.launched()
	refused := errors.New("the launcher did not accept the resumed start")
	p.rt.OnResume = func(context.Context) error {
		return errors.Join(runtime.ErrTaskPreparation, refused)
	}
	if err := p.deliver(); !errors.Is(err, refused) {
		t.Fatalf("the resumed start returned %v, want %v", err, refused)
	}
	bound := p.launched()
	if bound.BindingID != imported.BindingID || bound.Session != session ||
		bound.ProcessGeneration != generation+1 || bound.ProcessLocator != nil {
		t.Fatalf("the refused resume left launch %+v, want the imported session bound without a process", bound)
	}
	saved, found, err := p.st.ReadClaim(p.ctx, p.worker)
	if err != nil || !found || saved.State != supervise.StateQueued || saved.Generation != bound.ProcessGeneration {
		t.Fatalf("the refused resume left claim %+v, found=%t error=%v", saved, found, err)
	}
	p.rt.OnResume = nil
	p.restartFrom(saved)
	p.deliverSettled()
	recovered := p.launched()
	if recovered.BindingID != bound.BindingID || recovered.Session != session ||
		recovered.ProcessGeneration != bound.ProcessGeneration+1 || recovered.ProcessLocator == nil ||
		!slices.Equal(search.searched, []uint64{bound.ProcessGeneration}) {
		t.Fatalf("the restart left launch %+v after searches %v, want the retained session in one successor process", recovered, search.searched)
	}
	if resumes, spawns := len(p.rt.CallsOf("Resume")), len(p.rt.CallsOf("Spawn")); resumes != 2 || spawns != 0 {
		t.Fatalf("the refused and successful resumes left %d resumes and %d spawns, want two resumes only", resumes, spawns)
	}
}

type unfetchedCommitSpecs struct {
	custodyPlacementSpecs
	fetched atomic.Bool
}

func (s *unfetchedCommitSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	if !s.fetched.Load() {
		return runtime.SpawnSpec{}, missingCheckoutRevision(pacedLaunchHead)
	}
	return s.custodyPlacementSpecs.SpawnSpec(ctx, c)
}

func TestAFreshSessionsEarlierLaunchEndsOnlyWhenTheRuntimeSaysItsProcessEnded(t *testing.T) {
	t.Parallel()
	const earlier, session = "ses-earlier", "ses-implementer"
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull},
		func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
	p.sup.deps.TaskClaim, p.sup.deps.TaskProcessHeld, p.sup.deps.TaskSessionOwed = p.st.HasTaskClaim, p.st.TaskProcessHeld, p.st.TaskSessionOwed
	if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	p.deliverSettled()
	first := p.launch()
	m, unpin, found, err := p.sup.MachineOf(p.ctx, first.Claim)
	if err != nil || !found {
		t.Fatalf("load the worker: found %t, %v", found, err)
	}
	t.Cleanup(unpin)
	m.Wait()
	p.conns.Register(first.Claim, fake.NewConn())
	c := m.Claim()
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: c.Token, Generation: c.Generation, Session: earlier, SessionFile: "/sessions/earlier.jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: c.Token, Generation: c.Generation, Session: earlier},
	} {
		if err := m.Handle(p.ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	m.Wait()
	p.deliverSettled()
	m.Wait()
	if first = p.launch(); first.Session != earlier || first.ProcessLocator == nil || first.EndedAt != nil {
		t.Fatalf("the first launch is %+v, want it running in session %s", first, earlier)
	}
	p.w.dispatch = newImportingLaunchDispatch(p.dispatch)
	if err := m.Handle(p.ctx, supervise.RequestFreshSession{Claim: first.Claim, By: supervise.AskedByOperator}); err != nil {
		t.Fatalf("ask for a fresh session: %v", err)
	}
	m.Wait()
	if c := m.Claim(); c.Abandoned.Session != earlier || c.Session == earlier || c.Locator != nil {
		t.Fatalf("the fresh session left %+v, want session %s given up and no process held", c, earlier)
	}

	p.rt.ScriptProbeOf(first.Claim, fake.ProbeResult{Kind: runtime.Uncertain}, fake.ProbeResult{Kind: runtime.Gone})
	p.deliverSettled()
	m.Wait()
	if held := p.launch(); held.TaskLaunch != first.TaskLaunch || held.EndedAt != nil {
		t.Fatalf("with no word of the runtime on its process the launch is %+v, want launch %d open", held, first.Launch)
	}
	p.deliverSettled()
	m.Wait()
	ended, err := p.st.ReadTaskLaunch(p.ctx, first.TaskLaunch, first.TeamRun)
	if err != nil || ended.EndedAt == nil {
		t.Fatalf("once the runtime said its process ended the launch is %+v, %v, want it ended", ended, err)
	}
	conn := fake.NewConn()
	p.conns.Register(first.Claim, conn)
	if m.Claim().Session != session {
		p.sayReady(first.Claim, m)
		m.Wait()
	}
	p.deliverSettled()
	m.Wait()
	served := p.launch()
	if served.Launch != first.Launch+1 || served.Session != session || served.EndedAt != nil {
		t.Fatalf("the served launch is %+v, want launch %d in session %s", served, first.Launch+1, session)
	}
	if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != served.BindingID {
		t.Fatalf("the agent in the fresh session was sent %+v, want delivery %s once", prompts, served.BindingID)
	}
}

// TestTheLaunchAfterALostSessionKeepsItsTasksBranch: an agent's session is lost and its process runs on,
// so the next launch is bound to that process before it has a brief. The brief sends the agent to the
// branch that the lost launch named, in that branch's own working copy, where its unpushed work is. A lost
// launch that named no branch ran before the daemon named any, so the brief assigns no working copy. A
// branch of an imported placement comes before any that a launch recorded, so each row takes it out.
func TestTheLaunchAfterALostSessionKeepsItsTasksBranch(t *testing.T) {
	t.Parallel()
	const branch = "legion/LEGION-209.first"
	for _, tc := range []struct {
		name  string
		named *string
		want  string
	}{
		{"the lost launch named one", new(branch), branch},
		{"the lost launch named none", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newImportedBehindRelaunch(t, custodyTestIssue, "ses-earlier", 3)
			p.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
			m := p.relaunch()
			if err := p.importWorkflow(); err != nil {
				t.Fatalf("import the task workflow: %v", err)
			}
			lost := p.launched()
			if _, err := p.st.Pool().Exec(p.ctx, `update task_agent_launches set branch = $3 where issue = $1 and launch = $2`, lost.Issue, lost.Launch, tc.named); err != nil {
				t.Fatal(err)
			}
			p.dispatch.change(func() {
				launch := &p.dispatch.snapshot.Attempts[0].Launches[0]
				place := *launch.Placement
				place.PlaceKey = custodyTestIssue
				launch.Placement = &place
			})
			conn := fake.NewConn()
			p.conns.Register(p.worker, conn)
			p.sayReady(p.worker, m)
			m.Wait()
			p.deliverSettled()
			m.Wait()
			next := p.launched()
			if next.Launch != lost.Launch+1 || next.ProcessGeneration != m.Claim().Generation {
				t.Fatalf("the launch after the lost session is %+v, want launch %d bound to generation %d", next, lost.Launch+1, m.Claim().Generation)
			}
			var stored *string
			if err := p.st.Pool().QueryRow(p.ctx, `select branch from task_agent_launches where issue = $1 and attempt = $2::uuid and launch = $3`, next.Issue, next.Attempt, next.Launch).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored, tc.named) {
				t.Errorf("the launch after the lost session is stored with branch %s, want %s", branchText(stored), branchText(tc.named))
			}
			prompts := conn.Prompts()
			if len(prompts) != 1 {
				t.Fatalf("the agent was sent %d tasks, want one: %+v", len(prompts), prompts)
			}
			_, raw, marked := strings.Cut(prompts[0].Message, "\n\nTask report identity: ")
			var identity reportTaskIdentity
			if err := json.Unmarshal([]byte(raw), &identity); !marked || err != nil || identity.Branch != tc.want {
				t.Errorf("the brief after the lost session has the task identity %s (%v), want branch %q", raw, err, tc.want)
			}
		})
	}
}

func branchText(branch *string) string {
	if branch == nil {
		return "none"
	}
	return strconv.Quote(*branch)
}

func TestALaunchIsNotReservedForAProcessItsClaimNoLongerRuns(t *testing.T) {
	t.Parallel()
	const generation = 3
	p := newImportedBehindRelaunch(t, custodyTestIssue, "ses-earlier", generation)
	p.rt.ScriptResume(fake.SpawnResult{Err: runtime.ErrSessionFileMissing})
	running := p.relaunch().Claim()
	if err := p.importWorkflow(); err != nil {
		t.Fatalf("import the task workflow: %v", err)
	}
	lost := p.launched()
	if err := p.st.EndLostTaskSession(p.ctx, lost, running.Abandoned.At); err != nil {
		t.Fatal(err)
	}
	next := lost.TaskLaunch
	next.Launch++
	if _, err := p.st.ReserveRunningTaskLaunch(p.ctx, next, lost.TeamRun, p.worker, running.Generation+1); !errors.Is(err, store.ErrTaskCustodyChanged) {
		t.Fatalf("reserve a launch for a process the claim does not run: %v, want %v", err, store.ErrTaskCustodyChanged)
	}
	if held := p.launched(); held.TaskLaunch != lost.TaskLaunch {
		t.Fatalf("the refused reservation left launch %+v, want none after launch %d", held, lost.Launch)
	}
	if bound, err := p.st.ReserveRunningTaskLaunch(p.ctx, next, lost.TeamRun, p.worker, running.Generation); err != nil ||
		bound.TaskLaunch != next || bound.ProcessGeneration != running.Generation || bound.ProcessLocator == nil {
		t.Fatalf("the launch reserved for the process that runs is %+v, %v, want launch %d bound to generation %d", bound, err, next.Launch, running.Generation)
	}
}
