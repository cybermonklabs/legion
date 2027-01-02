package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	rosterParityNative      = "3c9d2e1f-4a5b-4c6d-8e7f-0a1b2c3d4e5f"
	rosterParityFresh       = "6f1c2b9e-3d4a-4e5f-8a7b-9c0d1e2f3a4b"
	rosterParityEarlier     = "8b3e4c5d-6f70-4182-93a4-b5c6d7e8f901"
	rosterParityOtherTeam   = "9c4f5d6e-7081-4293-a4b5-c6d7e8f90a1b"
	rosterParityFreshWorker = "task-0f1e2d3c4b5a69788796a5b4"
	rosterParityTester      = "d2e3f4a5-b6c7-4d8e-9f0a-1b2c3d4e5f60"
	rosterParityReturnBasis = `{"retry": {}}`
)

// TestTheReleaseForecastOfANativelyHeldArchitectIsTheRostersStart gives one Dispatch snapshot both to the project
// release's forecast of the next boot (bootLeaves) and to the task roster's passes over the issue (applyTaskSnapshot),
// for a released root architect that native task custody holds. The boot does not restart such a claim; only the
// roster can start it. So the forecast says the boot starts the architect exactly where the roster starts it.
//
// Each case names the forecast it expects, read from the forecast's own rules (nativeArchitectBootStarts), and the
// roster's two passes must end without an error: a forecast that knows nothing, or a roster that fails before its
// take, matches no case.
//
// The roster's start is counted as the fake runtime's Spawn and Resume calls whose spec names the architect's claim.
// The roster's side runs as the next boot does: the boot ends the project's releases (EndProjectReleasesAtBoot), and
// the issue's reconcile opens again each task grant a project release closed (resumeProjectTaskReleases) before its
// pass over the snapshot it read. A take goes to a fake Dispatch that opens the slot's next attempt by Dispatch's own
// rule and refuses a stale take with Dispatch's conflict status; a return of the slot's attempt opens its retry, whose
// previous attempt is the returned one (Dispatch's RetryTask). The roster's second pass reads the snapshot Dispatch
// returns after the first.
func TestTheReleaseForecastOfANativelyHeldArchitectIsTheRostersStart(t *testing.T) {
	t.Parallel()
	const repository = "acme/widgets"
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "owner", Repository: repository}
	plan := func(tasks ...dispatch.WorkflowTask) *dispatch.WorkflowPlan {
		return &dispatch.WorkflowPlan{ID: "plan", Tasks: tasks}
	}
	native := func(team string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: rosterParityNative, Task: task.ID, TaskKey: "build", TeamIssue: custodyTestIssue,
			TeamRun: team, PlanID: "plan", Definition: task, Current: true,
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: "architect"}}}
	}
	reopened := func(team string) dispatch.WorkflowAttempt {
		a := native(team)
		a.Current, a.Launches[0].Retired = false, true
		return a
	}
	launchReady := func(team string) dispatch.WorkflowTaskSlot {
		return dispatch.WorkflowTaskSlot{ID: task.ID, Key: "build", TeamRun: team, Attempt: rosterParityNative, LaunchReady: true,
			ReadinessRevision: 1}
	}
	ready := dispatch.WorkflowTaskSlot{ID: task.ID, Key: "build", Ready: true, ReadinessRevision: 1}
	afterFreshWorker := func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
		earlier := dispatch.WorkflowAttempt{ID: rosterParityEarlier, Task: task.ID, TaskKey: "build", TeamIssue: custodyTestIssue,
			TeamRun: team, PlanID: "plan", Definition: task,
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: rosterParityFreshWorker, Retired: true}}}
		newest := reopened(team)
		newest.Previous = earlier.ID
		return plan(task), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{earlier, newest}
	}

	for _, tc := range []struct {
		name           string
		stopMark       bool
		staleTake      bool
		answeredTake   string
		answeredReturn bool
		pendingReturn  bool
		releaseClosed  bool
		wantBoots      bool
		wantUnknown    bool
		rounds         []dispatch.WorkflowFailureRound
		podSlots       []claim.Agent
		work           func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt)
	}{
		{
			name: "settled_plan",
			work: func(string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return &dispatch.WorkflowPlan{ID: "settled-plan"}, nil, nil
			},
		},
		{
			name:      "launch_ready_slot_whose_attempt_ran_on_the_architect",
			wantBoots: true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return plan(task), []dispatch.WorkflowTaskSlot{launchReady(team)}, []dispatch.WorkflowAttempt{native(team)}
			},
		},
		{
			name:          "launch_ready_slot_on_the_architect_whose_grant_the_release_closed",
			releaseClosed: true,
			wantUnknown:   true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return plan(task), []dispatch.WorkflowTaskSlot{launchReady(team)}, []dispatch.WorkflowAttempt{native(team)}
			},
		},
		{
			name: "ready_slot_the_plan_gives_to_another_role",
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				implementer := task
				implementer.Agent = "implementer"
				return plan(implementer), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{reopened(team)}
			},
		},
		{
			name: "ready_slot_whose_newest_attempt_ran_on_a_fresh_worker",
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				later := dispatch.WorkflowAttempt{ID: rosterParityFresh, Task: task.ID, TaskKey: "build", TeamIssue: custodyTestIssue,
					TeamRun: team, PlanID: "plan", Definition: task, Previous: rosterParityNative,
					Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: rosterParityFreshWorker, Retired: true}}}
				return plan(task), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{reopened(team), later}
			},
		},
		{
			name:      "ready_slot_whose_newest_attempt_ran_on_the_architect_after_a_fresh_worker",
			wantBoots: true,
			work:      afterFreshWorker,
		},
		// The roster names the worker of a new attempt by the issue's pod (slotForTaskAgent): an agent that the pod has
		// no slot for takes a free place of it. The forecast names the architect's own claim, which holds where the pod
		// has the architect's slot beside its places, or has no places.
		{
			name:      "ready_slot_whose_newest_attempt_ran_on_the_architect_in_a_pod_with_free_places",
			podSlots:  []claim.Agent{claim.Agent(claim.RoleArchitect), claim.PodPlace(1), claim.PodPlace(2)},
			wantBoots: true,
			work:      afterFreshWorker,
		},
		{
			name:      "ready_slot_whose_newest_attempt_ran_on_the_architect_in_a_pod_without_places",
			podSlots:  []claim.Agent{claim.Agent(claim.RoleArchitect)},
			wantBoots: true,
			work:      afterFreshWorker,
		},
		{
			name: "launch_ready_slot_on_another_team_run_whose_attempt_names_the_custody_team",
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				slot := launchReady(team)
				slot.TeamRun = rosterParityOtherTeam
				return plan(task), []dispatch.WorkflowTaskSlot{slot}, []dispatch.WorkflowAttempt{native(team)}
			},
		},
		{
			name:     "launch_ready_slot_on_the_architect_whose_claim_a_person_stopped",
			stopMark: true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return plan(task), []dispatch.WorkflowTaskSlot{launchReady(team)}, []dispatch.WorkflowAttempt{native(team)}
			},
		},
		{
			name:     "ready_generated_production_slot_whose_attempt_ran_on_the_architect_whose_claim_a_person_stopped",
			stopMark: true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				const production = "generated/production/1/build"
				slot := launchReady(team)
				slot.Key, slot.Ready = production, true
				attempt := native(team)
				attempt.TaskKey = production
				return plan(task), []dispatch.WorkflowTaskSlot{slot}, []dispatch.WorkflowAttempt{attempt}
			},
		},
		{
			name:      "ready_slot_whose_take_from_before_a_persons_stop_is_stale",
			stopMark:  true,
			staleTake: true,
			wantBoots: true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				slot := ready
				slot.ReadinessRevision = 2
				return plan(task), []dispatch.WorkflowTaskSlot{slot}, []dispatch.WorkflowAttempt{reopened(team)}
			},
		},
		{
			name:         "ready_slot_whose_take_at_its_readiness_dispatch_refused",
			answeredTake: "refused",
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return plan(task), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{reopened(team)}
			},
		},
		{
			name:         "ready_slot_whose_take_at_its_readiness_dispatch_granted",
			answeredTake: "granted",
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return plan(task), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{reopened(team)}
			},
		},
		{
			name:           "ready_slot_whose_return_at_its_readiness_dispatch_refused",
			answeredTake:   "refused",
			answeredReturn: true,
			wantBoots:      true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return plan(task), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{reopened(team)}
			},
		},
		{
			name:           "ready_slot_whose_return_at_its_readiness_dispatch_granted",
			answeredTake:   "granted",
			answeredReturn: true,
			wantBoots:      true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return plan(task), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{reopened(team)}
			},
		},
		{
			name:          "ready_slot_whose_pending_take_returns_work",
			pendingReturn: true,
			wantUnknown:   true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				return plan(task), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{reopened(team)}
			},
		},
		{
			name:        "launch_ready_slot_whose_attempt_a_failed_round_returns",
			wantUnknown: true,
			rounds: []dispatch.WorkflowFailureRound{{ID: "round-1", Members: []string{rosterParityTester},
				Failed: []string{rosterParityNative}, Reports: []string{"receipt-tester"}}},
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				returned := native(team)
				returned.TeamProject, returned.Report = "LEGION", &report.Receipt{ID: "receipt-build"}
				tester := dispatch.WorkflowAttempt{ID: rosterParityTester, Task: "test", TaskKey: "test", TeamIssue: custodyTestIssue,
					TeamProject: "LEGION", TeamRun: team, PlanID: "plan",
					Definition: dispatch.WorkflowTask{ID: "test", Role: "tester", Agent: "tester", Repository: repository},
					Report:     &report.Receipt{ID: "receipt-tester"}, Decision: "fail",
					RoundState: &report.TaskRoundState{Failed: []string{rosterParityNative}}}
				return plan(task), []dispatch.WorkflowTaskSlot{launchReady(team)}, []dispatch.WorkflowAttempt{returned, tester}
			},
		},
		{
			name: "launch_ready_slot_that_names_no_attempt",
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				slot := launchReady(team)
				slot.Attempt = ""
				return plan(task), []dispatch.WorkflowTaskSlot{slot}, []dispatch.WorkflowAttempt{native(team)}
			},
		},
		{
			name:        "ready_slot_whose_task_has_two_newest_attempts",
			wantUnknown: true,
			work: func(team string) (*dispatch.WorkflowPlan, []dispatch.WorkflowTaskSlot, []dispatch.WorkflowAttempt) {
				parallel := dispatch.WorkflowAttempt{ID: rosterParityFresh, Task: task.ID, TaskKey: "build", TeamIssue: custodyTestIssue,
					TeamRun: team, PlanID: "plan", Definition: task,
					Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: rosterParityFreshWorker, Retired: true}}}
				return plan(task), []dispatch.WorkflowTaskSlot{ready}, []dispatch.WorkflowAttempt{reopened(team), parallel}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store = st, st
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			if tc.podSlots != nil {
				r.sup.deps.Runtime = builtPodRuntime{Runtime: r.rt, slots: tc.podSlots}
			}

			owner := stoppedByRelease(t, claim.RoleArchitect)
			owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, custodyTestIssue, claim.RoleArchitect), custodyTestIssue, custodyTestIssue
			if _, err := st.OpenTreeLifecycle(ctx, r.project, owner.Tree, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			if tc.stopMark {
				owner.LastStartRow, owner.StoppedStartRow = 3, 7
			}
			if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, owner.Issue); err != nil {
				t.Fatal(err)
			}
			machine, _, err := createPinnedForTest(t, r.sup, ctx, owner)
			if err != nil {
				t.Fatalf("supervise %s: %v", owner.Token, err)
			}
			var team string
			if err := st.Pool().QueryRow(ctx, `with owner_team as (insert into task_issue_custody (issue) values ($1) returning team_run)
				insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, session, process_generation, ended_at, team_run)
				select $1, 'build', $2::uuid, 1, $3, $4, $5, now(), team_run from owner_team
				returning team_run::text`, owner.Issue, rosterParityNative, owner.Token, owner.Session, owner.Generation).Scan(&team); err != nil {
				t.Fatalf("store the ended native launch of %s: %v", owner.Token, err)
			}
			if tc.staleTake {
				var stop int64
				if err := st.Pool().QueryRow(ctx, `with take as (insert into task_take_requests
						(issue, task_key, team_run, readiness_revision, reserved_outbox_row) values ($1, 'build', $2::uuid, 1, 5))
					select setval(pg_get_serial_sequence('outbox', 'id'), greatest($3, nextval(pg_get_serial_sequence('outbox', 'id'))))`,
					owner.Issue, team, owner.StoppedStartRow).Scan(&stop); err != nil {
					t.Fatalf("store the take of %s reserved before the person's stop: %v", owner.Issue, err)
				}
				take, pending, err := st.PendingTaskTake(ctx, owner.Issue, "build")
				if err != nil || !pending || take.ReadinessRevision != 1 || !owner.StopHoldsTake(take.ReservedOutboxRow) || stop < owner.StoppedStartRow {
					t.Fatalf("the premise: a pending take at readiness revision 1 that the stop at row %d holds, and the outbox past the stop; take %+v, pending %t, outbox at %d, %v",
						owner.StoppedStartRow, take, pending, stop, err)
				}
			}
			if tc.answeredTake != "" {
				var attempt *string
				if tc.answeredTake == "granted" {
					attempt = new(rosterParityFresh)
				}
				var returned *string
				if tc.answeredReturn {
					returned = new(rosterParityReturnBasis)
				}
				if _, err := st.Pool().Exec(ctx, `insert into task_take_requests (issue, task_key, team_run, readiness_revision, refused, attempt, return_basis)
					values ($1, 'build', $2::uuid, 1, $3, $4::uuid, $5::jsonb)`, owner.Issue, team, tc.answeredTake == "refused", attempt, returned); err != nil {
					t.Fatalf("store the take of %s that Dispatch %s at readiness revision 1, a return: %t: %v", owner.Issue, tc.answeredTake, tc.answeredReturn, err)
				}
				if take, pending, err := st.PendingTaskTake(ctx, owner.Issue, "build"); err != nil || pending {
					t.Fatalf("the premise: no pending take of %s beside the one Dispatch %s; pending %t %+v, %v", owner.Issue, tc.answeredTake, pending, take, err)
				}
			}
			if tc.pendingReturn {
				if _, err := st.Pool().Exec(ctx, `insert into task_take_requests (issue, task_key, team_run, readiness_revision, return_basis)
					values ($1, 'build', $2::uuid, 1, $3::jsonb)`, owner.Issue, team, rosterParityReturnBasis); err != nil {
					t.Fatalf("store the pending take of %s that returns work: %v", owner.Issue, err)
				}
				if take, pending, err := st.PendingTaskTake(ctx, owner.Issue, "build"); err != nil || !pending || take.ReturnBasis == "" {
					t.Fatalf("the premise: a pending take of %s that returns work; pending %t %+v, %v", owner.Issue, pending, take, err)
				}
			}
			stored, found, err := st.ReadClaim(ctx, owner.Token)
			if held := machine.Claim(); err != nil || !found || !stored.ProjectReleased() || !held.ProjectReleased() ||
				stored.Session != owner.Session || stored.StopHolds() != tc.stopMark || held.StopHolds() != tc.stopMark {
				t.Fatalf("the premise: the stored and supervised claim %s is released on its kept session, a stop holds it: %t; stored %+v, held %+v, found %t, %v",
					owner.Token, tc.stopMark, stored, held, found, err)
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: owner.Issue, Project: "LEGION", Status: "in_progress", Revision: 1, Open: true,
				Labeled: true, Repository: new(repository)}
			snapshot.Plan, snapshot.Tasks, snapshot.Attempts = tc.work(team)
			snapshot.FailureRounds = tc.rounds
			var release int64
			if err := st.Pool().QueryRow(ctx, `insert into project_releases (project, started_at, bound_at) values ($1, now(), now())
				returning id`, r.project).Scan(&release); err != nil {
				t.Fatalf("record the project release: %v", err)
			}
			if tc.releaseClosed {
				closed := time.Now()
				for i := range snapshot.Tasks {
					snapshot.Tasks[i].ClosedAt = &closed
					snapshot.Tasks[i].ReleaseID = taskReleaseID("project", release, owner.Issue, owner.Issue, snapshot.Tasks[i])
				}
			}
			board := newRosterParityDispatch(t, snapshot)
			architectStarts := func() (mine int, others []claim.Token) {
				for _, method := range []string{"Spawn", "Resume"} {
					for _, call := range r.rt.CallsOf(method) {
						if call.Spec.Claim == owner.Token {
							mine++
						} else {
							others = append(others, call.Spec.Claim)
						}
					}
				}
				return mine, others
			}
			if mine, others := architectStarts(); mine != 0 || len(others) != 0 {
				t.Fatalf("the premise: no process started before the forecast and the roster: architect %d, others %v", mine, others)
			}

			forecaster := &outbox{pool: st.Pool(), records: record.NewStore(), dispatchProject: "LEGION", project: r.project, taskStore: st,
				now: time.Now, log: quietLogger(), dispatch: board}
			forecast, err := forecaster.bootLeaves(ctx, []store.ProjectReleaseClaim{{Token: owner.Token, Tree: owner.Tree,
				Issue: owner.Issue, Role: owner.Role, Session: owner.Session, State: supervise.StateWorking}})
			if err != nil {
				t.Fatalf("forecast the next boot's start of %s: %v", owner.Token, err)
			}
			boots, unknown := forecast.starts(owner.Token)

			if _, err := st.EndProjectReleasesAtBoot(ctx, r.project, time.Now()); err != nil {
				t.Fatalf("the boot ends the project's releases: %v", err)
			}
			ended, err := st.EndedProjectReleaseIDs(ctx, r.project)
			if err != nil || !slices.Contains(ended, release) {
				t.Fatalf("the premise: the boot ended release %d; it ended %v, %v", release, ended, err)
			}
			w := &workflowRuntime{pool: st.Pool(), records: record.NewStore(), bootStore: st, dispatch: board,
				dispatchProject: "LEGION", projectID: r.project, log: quietLogger(), outbox: &outbox{supervisor: r.sup},
				requestClose: board.requestClose, releaseStopped: &releaseStoppedClaims{projectReleaseIDs: ended}}
			w.overSupervisor.Store(r.sup)
			first := board.current()
			if err := w.resumeProjectTaskReleases(ctx, board, first); err != nil {
				t.Fatalf("the boot opens again the task grants a project release closed: %v", err)
			}
			if reopened := board.reopenedGrants(); reopened != len(first.Tasks) && tc.releaseClosed || reopened != 0 && !tc.releaseClosed {
				t.Fatalf("the boot opened %d task grants again, want the grant of each of the %d tasks the release closed: %t",
					reopened, len(first.Tasks), tc.releaseClosed)
			}
			passes := []error{w.applyTaskSnapshot(ctx, first, board, nil)}
			second := board.current()
			passes = append(passes, w.applyTaskSnapshot(ctx, second, board, nil))
			started, others := architectStarts()
			takes, opened := board.taken()
			t.Logf("forecast: boot starts the architect %t, not known: %q; roster: architect starts %d, other starts %v, takes %d, opened %+v, pass errors %v",
				boots, unknown, started, others, takes, opened, passes)

			for i, err := range passes {
				if err != nil {
					t.Errorf("the roster's pass %d over the Dispatch state the forecast read failed: %v", i+1, err)
				}
			}
			if boots != tc.wantBoots || (unknown != "") != tc.wantUnknown {
				t.Errorf("the release forecasts that the next boot starts the architect: %t, not known: %q; want %t, not known: %t",
					boots, unknown, tc.wantBoots, tc.wantUnknown)
			}
			if takes != 0 && started+len(others) != 1 {
				t.Errorf("the roster took the task %d times and started %d processes (architect %d, others %v), want the one worker of the opened attempt started; pass errors %v",
					takes, started+len(others), started, others, passes)
			}
			switch {
			case unknown != "":
				t.Logf("only Dispatch can tell, the forecast says (%s); the roster's passes started the architect %d times", unknown, started)
			case boots && started != 1:
				t.Errorf("the release forecasts that the next boot starts the architect, and the roster's passes over the same Dispatch state started it %d times; pass errors %v",
					started, passes)
			case !boots && started != 0:
				t.Errorf("the release forecasts that the next boot leaves the architect stopped, and the roster's passes over the same Dispatch state started it %d times; pass errors %v",
					started, passes)
			}
		})
	}
}

type rosterParityDispatch struct {
	*dispatch.HTTPClient
	mu       sync.Mutex
	snapshot dispatch.WorkflowSnapshot
	takes    int
	opened   []dispatch.WorkflowAttempt
	reopened int
}

func newRosterParityDispatch(t *testing.T, snapshot dispatch.WorkflowSnapshot) *rosterParityDispatch {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		t.Logf("the fake Dispatch has no route %s %s", req.Method, req.URL.Path)
		http.NotFound(w, req)
	}))
	t.Cleanup(server.Close)
	return &rosterParityDispatch{HTTPClient: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), snapshot: snapshot}
}

func cloneRosterParitySnapshot(s dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	s.Tasks = slices.Clone(s.Tasks)
	s.Attempts = slices.Clone(s.Attempts)
	for i := range s.Attempts {
		s.Attempts[i].Launches = slices.Clone(s.Attempts[i].Launches)
	}
	return s
}

func (d *rosterParityDispatch) current() dispatch.WorkflowSnapshot {
	d.mu.Lock()
	defer d.mu.Unlock()
	return cloneRosterParitySnapshot(d.snapshot)
}

func (d *rosterParityDispatch) taken() (int, []dispatch.WorkflowAttempt) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.takes, slices.Clone(d.opened)
}

func (d *rosterParityDispatch) reopenedGrants() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.reopened
}

func (d *rosterParityDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if issue != d.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("the fake Dispatch holds no workflow of %s", issue)
	}
	return cloneRosterParitySnapshot(d.snapshot), nil
}

func (d *rosterParityDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return dispatch.Issue{Key: key, Project: d.snapshot.Project, Status: d.snapshot.Status, LastSeq: d.snapshot.Revision,
		HandedOver: d.snapshot.Labeled}, nil
}

func (d *rosterParityDispatch) TakeTask(_ context.Context, issue, task string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.takes++
	s := &d.snapshot
	at := slices.IndexFunc(s.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == task })
	if issue != s.Issue || at == -1 || s.Plan == nil {
		return dispatch.TaskGrant{}, fmt.Errorf("the fake Dispatch holds no task %s of %s", task, issue)
	}
	slot := &s.Tasks[at]
	planned := slices.IndexFunc(s.Plan.Tasks, func(t dispatch.WorkflowTask) bool { return t.ID == slot.ID })
	retry := take.Retry != nil && take.Retry.Attempt != ""
	if planned == -1 || slot.ReadinessRevision != take.ReadinessRevision || take.TeamRun == "" || !retry && !slot.Ready ||
		retry && (slot.Attempt != take.Retry.Attempt || slot.TeamRun != take.TeamRun) {
		return dispatch.TaskGrant{}, &dispatch.Error{Status: http.StatusConflict,
			Message: fmt.Sprintf("the fake Dispatch refuses the stale take of %s task %s: %+v", issue, task, take)}
	}
	previous := slot.Attempt
	if previous == "" {
		for i := len(s.Attempts) - 1; i >= 0; i-- {
			if s.Attempts[i].TaskKey == slot.Key {
				previous = s.Attempts[i].ID
				break
			}
		}
	}
	for i := range s.Attempts {
		if s.Attempts[i].TaskKey == slot.Key {
			s.Attempts[i].Current = false
		}
	}
	attempt := dispatch.WorkflowAttempt{ID: fmt.Sprintf("5e1d0c2b-7a6f-4e3d-9c8b-%012x", len(d.opened)+1), Task: slot.ID,
		TaskKey: slot.Key, TeamRun: take.TeamRun, TeamIssue: issue, PlanID: s.Plan.ID, Definition: s.Plan.Tasks[planned],
		Previous: previous, Current: true}
	if retry {
		if source, found := taskAttemptOf(*s, previous); found {
			attempt.TeamProject = source.TeamProject
		}
	}
	s.Attempts = append(s.Attempts, attempt)
	d.opened = append(d.opened, attempt)
	slot.Attempt, slot.TeamRun, slot.Ready, slot.LaunchReady = attempt.ID, take.TeamRun, false, true
	s.Revision++
	return dispatch.TaskGrant{Task: slot.Key, Attempt: attempt.ID, TeamRun: take.TeamRun}, nil
}

func (d *rosterParityDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.snapshot
	at := slices.IndexFunc(s.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == attempt })
	if issue != s.Issue || at == -1 || binding.TeamRun != s.Attempts[at].TeamRun || binding.BindingID == "" {
		return report.Confirmation{}, fmt.Errorf("the fake Dispatch holds no launch %d of %s attempt %s for %+v", number, issue, attempt, binding)
	}
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: binding.Repository}
	recorded, kept := placement, placement
	launch := dispatch.WorkflowLaunch{Number: number, Session: binding.Session, Agent: binding.AgentKey, BindingID: binding.BindingID,
		Placement: &recorded, ReportWriteRoute: report.DurableWriteRoute}
	launches := &s.Attempts[at].Launches
	if i := slices.IndexFunc(*launches, func(l dispatch.WorkflowLaunch) bool { return l.Number == number }); i != -1 {
		(*launches)[i] = launch
	} else {
		*launches = append(*launches, launch)
	}
	return report.Confirmation{Placement: &kept, ReportWriteRoute: report.DurableWriteRoute}, nil
}

func (d *rosterParityDispatch) RetireReportLaunch(_ context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := range d.snapshot.Attempts {
		a := &d.snapshot.Attempts[i]
		if a.ID != attempt || issue != d.snapshot.Issue {
			continue
		}
		for j := range a.Launches {
			if a.Launches[j].Number == number {
				a.Launches[j].Retired = true
				return report.Retirement{}, nil
			}
		}
	}
	return report.Retirement{}, fmt.Errorf("the fake Dispatch holds no launch %d of %s attempt %s", number, issue, attempt)
}

func (d *rosterParityDispatch) CloseTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.snapshot
	at := slices.IndexFunc(s.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == task })
	if issue != s.Issue || at == -1 || input.ReleaseID == "" || s.Tasks[at].TeamRun != input.TeamRun || s.Tasks[at].Attempt != input.Attempt {
		return dispatch.TaskRelease{}, fmt.Errorf("the fake Dispatch holds no grant of %s task %s for %+v", issue, task, input)
	}
	slot := &s.Tasks[at]
	if slot.ClosedAt == nil {
		closed := time.Now()
		slot.ClosedAt, slot.ReleaseID = &closed, input.ReleaseID
		s.Revision++
	}
	return dispatch.TaskRelease{Task: task, ReleaseID: slot.ReleaseID, ClosedAt: slot.ClosedAt, Launches: []dispatch.TaskLaunchEnd{}}, nil
}

func (d *rosterParityDispatch) OpenTaskRelease(_ context.Context, issue, task string, input dispatch.TaskReleaseOpen) (dispatch.TaskRelease, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.snapshot
	at := slices.IndexFunc(s.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == task })
	if issue != s.Issue || at == -1 || s.Tasks[at].ClosedAt == nil || s.Tasks[at].ReleaseID != input.ReleaseID || s.Tasks[at].TeamRun != input.TeamRun {
		return dispatch.TaskRelease{}, fmt.Errorf("the fake Dispatch holds no closed grant of %s task %s for %+v", issue, task, input)
	}
	s.Tasks[at].ClosedAt, s.Tasks[at].ReleaseID = nil, ""
	s.Revision++
	d.reopened++
	return dispatch.TaskRelease{Task: task, ReleaseID: input.ReleaseID}, nil
}

func (d *rosterParityDispatch) requestClose(_ context.Context, issue string, _ dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	return dispatch.CloseRecord{}, errors.New("the fake Dispatch closes no issue: " + issue)
}
