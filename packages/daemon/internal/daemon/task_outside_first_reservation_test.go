package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const firstReservationSource = "SOURCE-7"

func newOutsideBeforeReservation(t *testing.T) (*store.Store, store.SavedTaskTake) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	team, err := st.EnsureAdmittedTaskTeamRun(ctx, "LEGION", custodyTestIssue)
	if err != nil || team == "" {
		t.Fatalf("create the admitted task team: %q, %v", team, err)
	}
	take, err := st.ReserveOutsideTaskTake(ctx, custodyTestIssue, team, firstReservationSource, "default/build", 7,
		`{"team_issue":"LEGION-209","capability":{"repository":"example/project","role":"implementer"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	assertOutsideBeforeReservation(t, st, take)
	return st, take
}

func assertOutsideBeforeReservation(t *testing.T, st *store.Store, take store.SavedTaskTake) {
	t.Helper()
	var attempt string
	var launches int
	if err := st.Pool().QueryRow(t.Context(), `select r.attempt::text,
		(select count(*) from task_agent_launches l where l.team_run = r.team_run)
		from task_take_requests r where r.request_id = $1::uuid and r.issue = $2 and r.team_run = $3::uuid and not r.refused`,
		take.RequestID, take.Issue, take.TeamRun).Scan(&attempt, &launches); err != nil || attempt != custodyTestAttempt || launches != 0 {
		t.Fatalf("persisted outside take attempt = %q, launch rows = %d, error = %v, want %s and no launch", attempt, launches, err, custodyTestAttempt)
	}
}

func outsideBeforeReservationSnapshot(take store.SavedTaskTake, held bool) dispatch.WorkflowSnapshot {
	task := dispatch.WorkflowTask{ID: "build", Role: "implementer"}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, Task: task.ID, TaskKey: take.Task,
		TeamIssue: custodyTestIssue, TeamProject: "LEGION", TeamRun: take.TeamRun, Current: held, Definition: task}
	slot := dispatch.WorkflowTaskSlot{ID: task.ID, Key: take.Task, Role: task.Role, ReadinessRevision: take.ReadinessRevision}
	if held {
		slot.TeamRun, slot.Attempt, slot.LaunchReady = take.TeamRun, attempt.ID, true
	} else {
		slot.ReadinessRevision++
	}
	return dispatch.WorkflowSnapshot{Issue: take.Issue, Project: "SOURCE", Revision: slot.ReadinessRevision, Open: true, Status: "backlog",
		Plan: &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{task}}, Tasks: []dispatch.WorkflowTaskSlot{slot},
		Attempts: []dispatch.WorkflowAttempt{attempt}}
}

func TestOutsideTaskTransferKeepsHeldGrant(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	var takes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request dispatch.TaskTake
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/issues/"+take.Issue+"/tasks/"+take.Task+"/take" ||
			json.NewDecoder(r.Body).Decode(&request) != nil || request.HeldAttempt != custodyTestAttempt ||
			request.TeamIssue != custodyTestIssue || request.TeamRun != take.TeamRun ||
			request.ArchitectSession != "session-authenticated-architect" || request.ReadinessRevision != take.ReadinessRevision {
			t.Errorf("held take used the wrong custody: %s %s %+v", r.Method, r.URL.Path, request)
			w.WriteHeader(http.StatusConflict)
			return
		}
		takes.Add(1)
		writeOutsideTaskTestJSON(t, w, dispatch.TaskGrant{Task: take.Task, Attempt: custodyTestAttempt, TeamRun: take.TeamRun})
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	queue, err := newTaskIssueQueue(work, client, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := store.OutsideTaskGrant{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt,
		Team: custodyTestIssue, TeamRun: take.TeamRun}
	for _, test := range []struct {
		name       string
		change     func(*dispatch.WorkflowSnapshot)
		otherTeam  string
		keep, held bool
	}{
		{name: "wrong slot key with identical slugs", change: func(source *dispatch.WorkflowSnapshot) {
			source.Attempts[0].TaskKey = "default/different"
		}},
		{name: "missing slot and attempt keys", change: func(source *dispatch.WorkflowSnapshot) {
			source.Tasks[0].Key, source.Attempts[0].TaskKey = "", ""
			source.Tasks[0].ID, source.Plan.Tasks[0].ID = "generate-client", "generate-client"
		}},
		{name: "held by a different team", keep: true, otherTeam: "LEGION-210", change: func(source *dispatch.WorkflowSnapshot) {
			source.Attempts[0].TeamIssue = "LEGION-210"
		}},
		{name: "wrong team project", change: func(source *dispatch.WorkflowSnapshot) {
			source.Attempts[0].TeamProject = "SOURCE"
		}},
		{name: "wrong team run", change: func(source *dispatch.WorkflowSnapshot) {
			source.Attempts[0].TeamRun = "747d3ac3-cdf4-45b2-900b-6d8eb572b011"
		}},
		{name: "stale attempt", change: func(source *dispatch.WorkflowSnapshot) {
			source.Attempts[0].Current = false
		}},
		{name: "attempt is not the slot holder", change: func(source *dispatch.WorkflowSnapshot) {
			source.Tasks[0].Attempt = "471414dc-2763-47f1-97fe-fdd1cc12d30d"
		}},
		{name: "closed without a release", change: func(source *dispatch.WorkflowSnapshot) {
			closed := time.Now()
			source.Tasks[0].ClosedAt, source.Attempts[0].Current = &closed, false
		}},
		{name: "closed with a release", keep: true, change: func(source *dispatch.WorkflowSnapshot) {
			closed := time.Now()
			source.Tasks[0].ClosedAt, source.Tasks[0].ReleaseID, source.Attempts[0].Current = &closed, custodyTestRelease, false
		}},
		{name: "cancelled", keep: true, change: func(source *dispatch.WorkflowSnapshot) {
			source.Tasks[0].Cancelled, source.Attempts[0].Current = true, false
		}},
		{name: "renamed live slot", keep: true, held: true, change: func(source *dispatch.WorkflowSnapshot) {
			source.Tasks[0].ID, source.Plan.Tasks[0].ID = "generate-client", "generate-client"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := outsideBeforeReservationSnapshot(take, true)
			test.change(&source)
			grants := outsideTaskGrantsIn("LEGION", source)
			filtered := outsideSourceSnapshot("LEGION", source)
			if test.keep {
				wantGrant := want
				if test.otherTeam != "" {
					wantGrant.Team = test.otherTeam
				}
				if !slices.Equal(grants, []store.OutsideTaskGrant{wantGrant}) || len(filtered.Tasks) != 1 ||
					filtered.Tasks[0].Key != take.Task || filtered.Tasks[0].ID != source.Tasks[0].ID ||
					len(filtered.Attempts) != 1 || filtered.Attempts[0].ID != custodyTestAttempt || filtered.Attempts[0].Task != "build" {
					t.Errorf("lost the exact outside grant or source slot: grants %+v, filtered %+v", grants, filtered)
				}
			} else if len(grants) != 0 || len(filtered.Tasks) != 0 || len(filtered.Attempts) != 0 {
				t.Errorf("kept a mismatched outside grant or source slot: grants %+v, filtered %+v", grants, filtered)
			}
			before := takes.Load()
			got, err := queue.takeOutsideTask(ctx, custodyTestIssue, take.TeamRun, "session-authenticated-architect", source, take.Task, nil, ctx.Err)
			if test.held {
				if err != nil || got.Task != take.Task || got.Attempt != custodyTestAttempt || got.TeamRun != take.TeamRun || takes.Load() != before+1 {
					t.Fatalf("held take did not read back the original grant: %+v, %v, requests %d", got, err, takes.Load()-before)
				}
			} else if !errors.Is(err, store.ErrTaskCustodyChanged) || takes.Load() != before {
				t.Fatalf("held take did not reject invalid custody: %+v, %v, requests %d", got, err, takes.Load()-before)
			}
		})
	}
}

func TestOutsideTaskTransferRemembersExactRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	work := &workflowRuntime{bootStore: st, dispatchProject: "LEGION"}
	prior := store.OutsideTaskGrant{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt,
		Team: custodyTestIssue, TeamRun: take.TeamRun}
	if err := st.RememberOutsideTaskGrants(ctx, []store.OutsideTaskGrant{prior}); err != nil {
		t.Fatal(err)
	}
	original := outsideBeforeReservationSnapshot(take, true)
	releaseID := outsideTeamTaskReleaseID(custodyTestIssue, take.Issue, original.Tasks[0])
	const otherAttempt = "471414dc-2763-47f1-97fe-fdd1cc12d30d"
	for _, test := range []struct {
		name   string
		change func(*dispatch.WorkflowSnapshot)
		want   string
	}{
		{name: "wrong team", change: func(source *dispatch.WorkflowSnapshot) {
			source.Attempts[0].TeamIssue = "LEGION-210"
		}},
		{name: "wrong slot key with identical slugs", change: func(source *dispatch.WorkflowSnapshot) {
			source.Attempts[0].TaskKey = "default/different"
		}},
		{name: "missing slot and attempt keys", change: func(source *dispatch.WorkflowSnapshot) {
			source.Tasks[0].Key, source.Attempts[0].TaskKey = "", ""
			source.Tasks[0].ID, source.Plan.Tasks[0].ID = "generate-client", "generate-client"
			previous := original.Tasks[0]
			previous.Key = ""
			source.Tasks[0].ReleaseID = outsideTeamTaskReleaseID(custodyTestIssue, take.Issue, previous)
		}},
		{name: "release belongs to a different attempt", change: func(source *dispatch.WorkflowSnapshot) {
			source.Attempts[0].ID = otherAttempt
		}},
		{name: "released attempt still occupies the slot", change: func(source *dispatch.WorkflowSnapshot) {
			source.Tasks[0].Attempt = custodyTestAttempt
		}},
		{name: "wrong release ID", change: func(source *dispatch.WorkflowSnapshot) {
			source.Tasks[0].ReleaseID = custodyTestRelease
		}},
		{name: "renamed opened slot", want: releaseID, change: func(source *dispatch.WorkflowSnapshot) {
			source.Tasks[0].ID, source.Plan.Tasks[0].ID = "generate-client", "generate-client"
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := outsideBeforeReservationSnapshot(take, false)
			source.Tasks[0].Ready, source.Tasks[0].ReleaseID = true, releaseID
			test.change(&source)
			if err := work.rememberCompletedOutsideReleases(ctx, source, custodyTestIssue, take.TeamRun); err != nil {
				t.Fatal(err)
			}
			var got string
			var rows int
			err := st.Pool().QueryRow(ctx, `select count(*), coalesce(max(release_id::text) filter
				(where attempt = $4::uuid and task_key = $3), '')
				from task_outside_grants where team_run = $1::uuid and issue = $2`,
				take.TeamRun, take.Issue, take.Task, custodyTestAttempt).Scan(&rows, &got)
			if err != nil || rows != 1 || got != test.want {
				t.Fatalf("stored %d grants with original release ID %q, want one with %q: %v", rows, got, test.want, err)
			}
		})
	}
}

func TestRecordedOutsideTakeHoldsCapacityBeforeFirstReservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	own := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Revision: 1, Open: true, Status: "in_progress", Labeled: true,
		Plan:     &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "wait", Role: "tester"}}},
		Tasks:    []dispatch.WorkflowTaskSlot{{ID: "wait", Key: "default/wait", Attempt: "own-wait", TeamRun: take.TeamRun, LaunchReady: true}},
		Attempts: []dispatch.WorkflowAttempt{{ID: "own-wait", Task: "wait", TaskKey: "default/wait", TeamRun: take.TeamRun, Current: true}},
		People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: &report.TaskWait{
			ID: "44ce307b-0dc3-4cb1-8b84-da5a82ec1f56", Task: "default/wait", Attempt: "own-wait", Current: true,
			WaitingOn: "a check result", WakeAt: time.Now().Add(time.Hour),
		}}}}}
	var released atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + custodyTestIssue + "/workflow":
			writeOutsideTaskTestJSON(t, w, own)
		case "GET /api/v2/issues/" + firstReservationSource + "/workflow":
			writeOutsideTaskTestJSON(t, w, outsideBeforeReservationSnapshot(take, !released.Load()))
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, admission: admission, engine: engine,
		dispatch: client, dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return w.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues = queue
	hint := intake.IssueHint{Issue: custodyTestIssue, Reload: true}
	check := func(wantSlot bool) {
		t.Helper()
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatal(err)
		}
		var slotted, marked bool
		if err := st.Pool().QueryRow(ctx, `select exists (select 1 from slots where issue = i.key), i.released_for_wait_at is not null
			from issues i where key = $1`, custodyTestIssue).Scan(&slotted, &marked); err != nil || slotted != wantSlot || marked == wantSlot {
			t.Fatalf("after the team's wait: admitted slot = %t, released-for-wait = %t, error = %v, want %t/%t", slotted, marked, err, wantSlot, !wantSlot)
		}
		assertOutsideBeforeReservation(t, st, take)
	}
	check(true)
	released.Store(true)
	check(false)
}

func TestRecordedOutsideTakeFencesResumeBeforeFirstReservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	var resumed, released atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, seq := "backlog", 2
		if resumed.Load() {
			status, seq = "todo", 3
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/issues":
			writeOutsideTaskTestJSON(t, w, []dispatch.IssueSummary{})
		case "GET /api/v1/issues/" + custodyTestIssue + "/events":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"id":%[1]d,"seq":%[1]d,"type":"issue.updated","issue_key":%[2]q,
				"actor":{"kind":"user","id":"alice"},"payload":{"key":%[2]q,"status":%[3]q,"changed":["status"]}}]`, seq, custodyTestIssue, status)
		case "GET /api/v2/issues/" + custodyTestIssue + "/workflow":
			writeOutsideTaskTestJSON(t, w, dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Revision: int64(seq), Open: true, Status: status, Labeled: true})
		case "GET /api/v2/issues/" + firstReservationSource + "/workflow":
			writeOutsideTaskTestJSON(t, w, outsideBeforeReservationSnapshot(take, !released.Load()))
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
	var applied atomic.Int32
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error {
		applied.Add(1)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(ctx)
	cancel()
	queue.life = life
	w.taskIssues = queue
	read := func(seq int64) error {
		return queue.reconcile(ctx, intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: seq, Event: seq})
	}
	check := func(want string, calls int32) {
		t.Helper()
		if held, err := st.IssueStopSource(ctx, custodyTestIssue); err != nil || held != want || applied.Load() != calls {
			t.Fatalf("stopped_by = %q, reconciled = %d, error = %v, want %q/%d", held, applied.Load(), err, want, calls)
		}
		assertOutsideBeforeReservation(t, st, take)
	}
	if err := read(2); err != nil {
		t.Fatal(err)
	}
	check(custodyTestIssue, 1)
	resumed.Store(true)
	if err := read(3); err == nil {
		t.Fatal("the resume applied while the exact recorded outside take still holds custody before first reservation")
	}
	check(custodyTestIssue, 1)
	released.Store(true)
	if err := read(3); err != nil {
		t.Fatalf("replay the original resume after Dispatch released the exact outside take: %v", err)
	}
	check("", 2)
}

func TestObservedOutsideWorkspaceFailureEndsWithItsResult(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"first_end", "concurrent_release", "executing_team_releases_first", "launcher_exit_before_claim_record"} {
		t.Run(stage, func(t *testing.T) {
			checkObservedOutsideWorkspaceFailure(t, stage)
		})
	}
}

func checkObservedOutsideWorkspaceFailure(t *testing.T, stage string) {
	t.Helper()
	ctx := t.Context()
	launcherOnly := stage == "launcher_exit_before_claim_record"
	releaseFirst := stage == "executing_team_releases_first" || launcherOnly
	st, take := newOutsideBeforeReservation(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	worker, err := claim.NewToken(rig.project, custodyTestIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	workerClaim := supervise.Claim{Token: worker, Issue: custodyTestIssue, Project: rig.project,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1}
	if err := st.AdmitTaskClaim(ctx, workerClaim); err != nil {
		t.Fatal(err)
	}
	identity := claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, identity, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: worker, Incarnation: runtime.SandboxIncarnation("team-pod", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "team", PodUID: "team-pod",
			Container: runtime.IssuePodContainer, Generation: 1, TaskRepository: "example/project"}}
	if err := st.BindTaskProcessAt(ctx, launch, loc); err != nil {
		t.Fatal(err)
	}
	ended := time.Now()
	if !launcherOnly {
		workerClaim.State, workerClaim.Locator, workerClaim.EndKeptTask = supervise.StateQueued, &loc, true
		workerClaim.ProcessEnded = supervise.EndedProcess{At: ended, Generation: 1, Incarnation: loc.Incarnation}
		workerClaim.EndedWork = supervise.EndedWork{At: ended, Generation: 1, Cause: "its workspace could not be opened",
			Death: runtime.DeathWorkspaceUnopenable, Died: true}
		if over, err := st.PutClaim(ctx, workerClaim); err != nil || over {
			t.Fatalf("persist the observed end: over=%t, error=%v", over, err)
		}
	}
	kept, present, err := st.ReadClaim(ctx, worker)
	if err != nil || !present || kept.State != workerClaim.State ||
		kept.ProcessEndedAt().IsZero() != launcherOnly || kept.EndedWork.Death != workerClaim.EndedWork.Death {
		t.Fatalf("persisted claim state=%s, ended=%+v, work=%+v, present=%t, error=%v",
			kept.State, kept.ProcessEnded, kept.EndedWork, present, err)
	}
	saved, err := st.ReadTaskLaunch(ctx, identity, take.TeamRun)
	if err != nil || saved.ProcessLocator == nil || saved.ProcessLocator.Incarnation != loc.Incarnation ||
		saved.EndedAt != nil || saved.ProcessGeneration != 1 || saved.Session != "" {
		t.Fatalf("before reconciliation got launch %+v, %v; want an active exact launch without a session", saved, err)
	}
	if stage == "first_end" {
		if _, err := st.Pool().Exec(ctx, `create function check_outside_workspace_end() returns trigger language plpgsql as $$
		begin
			if not exists (select 1 from task_agent_launches where binding_id = new.binding_id
				and end_result = 'workspace_unopenable' and process_generation = 0) then
				raise exception 'the first durable outside end lost its workspace setup result';
			end if;
			return new;
		end $$;
		create constraint trigger check_outside_workspace_end after update on task_agent_launches
			deferrable initially deferred for each row
			when (old.issue = 'SOURCE-7' and old.ended_at is null and new.ended_at is not null)
			execute function check_outside_workspace_end()`); err != nil {
			t.Fatal(err)
		}
	}
	var stopped atomic.Int32
	fixture := &outsideScopeFixture{Runtime: rig.rt, prove: func(ctx context.Context, target runtime.Locator, generation uint64) error {
		if target.Claim != worker || target.Incarnation != loc.Incarnation || generation != 1 {
			return fmt.Errorf("stopped scope %s/%s/%d, want the saved process", target.Claim, target.Incarnation, generation)
		}
		stopped.Add(1)
		if stage == "concurrent_release" {
			if err := st.RecordObservedTaskExit(ctx, saved, runtime.Observation{Locator: loc, Kind: runtime.Gone, At: ended}); err != nil {
				return fmt.Errorf("record concurrent release: %w", err)
			}
			return errors.New("the concurrent release already stopped the scope")
		}
		return nil
	}}
	rig.sup.deps.Runtime = fixture
	if launcherOnly {
		rig.sup.deps.Runtime = outsideWorkspaceExitFixture{outsideScopeFixture: fixture, observe: func(located runtime.Locator) (runtime.Observation, error) {
			if stopped.Load() != 1 || located.Claim != worker || located.Incarnation != loc.Incarnation {
				return runtime.Observation{}, fmt.Errorf("probe before exact scope stop or for the wrong process: %+v", located)
			}
			return runtime.Observation{Locator: loc, Kind: runtime.Gone, At: ended,
				Cause: runtime.DeathCause{Kind: runtime.DeathWorkspaceUnopenable}}, nil
		}}
	}
	var ends, opens atomic.Int32
	path := "/api/v2/issues/" + take.Issue + "/runs/" + identity.Attempt + "/launches/1"
	const releaseID = "fixture-team-release"
	openPath := "/api/v2/issues/" + take.Issue + "/tasks/" + take.Task + "/release/open"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if releaseFirst && r.Method == http.MethodPost && r.URL.Path == openPath {
			var proof dispatch.TaskReleaseOpen
			decodeErr := json.NewDecoder(r.Body).Decode(&proof)
			if decodeErr != nil || proof.TeamRun != take.TeamRun || proof.ReleaseID != releaseID ||
				proof.Ended == nil || len(proof.Ended) != 0 || ends.Load() != 1 {
				t.Errorf("Open proof = %+v, %v, after %d typed retirements; want one typed retirement before Open", proof, decodeErr, ends.Load())
			}
			opens.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(dispatch.TaskRelease{Task: take.Task, ReleaseID: releaseID})
			return
		}
		if r.Method != http.MethodDelete || r.URL.Path != path || r.URL.Query().Get("result") != report.WorkspaceUnopenable ||
			r.Header.Get("X-Dispatch-Task-Binding") != launch.BindingID {
			t.Errorf("unexpected retirement %s %s", r.Method, r.URL)
			http.Error(w, "expected the exact workspace-open retirement", http.StatusBadRequest)
			return
		}
		durable, err := st.ReadTaskLaunch(r.Context(), identity, take.TeamRun)
		if err != nil || durable.EndedAt == nil || durable.EndResult != report.WorkspaceUnopenable || durable.ProcessGeneration != 0 {
			t.Errorf("typed retirement preceded the durable workspace-open result: launch=%+v, error=%v", durable, err)
		}
		ends.Add(1)
		if releaseFirst {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(report.Retirement{Result: report.WorkspaceUnopenable})
			return
		}
		// Keep this attempt ended so this test exercises no replacement launch.
		http.Error(w, "retirement acknowledgement withheld", http.StatusConflict)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, outbox: &outbox{supervisor: rig.sup},
		dispatch: client, dispatchProject: "LEGION", projectID: rig.project}
	if releaseFirst {
		err = w.openTaskGrant(ctx, client, take.Issue, take.TeamRun, dispatch.TaskRelease{
			Task: take.Task, ReleaseID: releaseID,
			Launches: []dispatch.TaskLaunchEnd{{Attempt: identity.Attempt, Number: identity.Launch, BindingID: launch.BindingID}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if opens.Load() != 1 {
			t.Fatalf("sent %d Open requests, want one", opens.Load())
		}
	} else {
		snapshot := outsideBeforeReservationSnapshot(take, true)
		err = w.runSelectedTask(ctx, client, snapshot, snapshot.Tasks[0], snapshot.Attempts[0])
	}
	if ends.Load() != 1 || stopped.Load() != 1 {
		t.Fatalf("observed stops=%d and exact retirements=%d, error=%v; want one of each", stopped.Load(), ends.Load(), err)
	}
	saved, err = st.ReadTaskLaunch(ctx, identity, take.TeamRun)
	if err != nil || saved.EndedAt == nil || saved.ProcessGeneration != 0 || saved.EndResult != report.WorkspaceUnopenable {
		t.Fatalf("first durable outside end = %+v, %v; want the workspace-open result", saved, err)
	}
}

type outsideWorkspaceExitFixture struct {
	*outsideScopeFixture
	observe func(runtime.Locator) (runtime.Observation, error)
}

func (r outsideWorkspaceExitFixture) Probe(_ context.Context, loc runtime.Locator) (runtime.Observation, error) {
	return r.observe(loc)
}

func TestOutsideTaskResumeAfterConfirmedOpenWithPrivateSource(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		lost bool
	}{{"acknowledged", false}, {"lost Open reply", true}} {
		t.Run(test.name, func(t *testing.T) {
			checkOutsideTaskResumeAfterOpen(t, test.lost)
		})
	}
}

func checkOutsideTaskResumeAfterOpen(t *testing.T, lost bool) {
	t.Helper()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	const secondTask = "default/check"
	const secondAttempt = "471414dc-2763-47f1-97fe-fdd1cc12d30d"
	second, err := st.ReserveOutsideTaskTake(ctx, custodyTestIssue, take.TeamRun, take.Issue, secondTask, 8, take.TakeBasis)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, second, secondAttempt); err != nil {
		t.Fatal(err)
	}

	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	worker, err := claim.NewToken(rig.project, custodyTestIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Issue: custodyTestIssue, Project: rig.project,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	identity := claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, identity, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: worker, Incarnation: runtime.SandboxIncarnation("team-pod", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "team", PodUID: "team-pod",
			Container: runtime.IssuePodContainer, Generation: 1, TaskRepository: "example/project"}}
	if err := st.BindTaskProcessAt(ctx, launch, loc); err != nil {
		t.Fatal(err)
	}

	type grant struct {
		key, attempt string
		ended        []dispatch.TaskLaunchEnd
		closed       atomic.Pointer[dispatch.TaskRelease]
		opened       atomic.Bool
	}
	first := &grant{key: take.Task, attempt: custodyTestAttempt,
		ended: []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1, BindingID: launch.BindingID}}}
	other := &grant{key: second.Task, attempt: secondAttempt, ended: []dispatch.TaskLaunchEnd{}}
	grants := []*grant{first, other}
	unprovedScope := errors.New("the exact task process has not ended")
	var scopeEnded bool
	scope := &outsideScopeFixture{Runtime: rig.rt, prove: func(_ context.Context, target runtime.Locator, generation uint64) error {
		if target.Claim != worker || target.Incarnation != loc.Incarnation || generation != 1 || first.closed.Load() == nil {
			return fmt.Errorf("the scope stop did not follow the exact Close: %s/%d", target.Claim, generation)
		}
		if !scopeEnded {
			return unprovedScope
		}
		return nil
	}}
	rig.sup.deps.Runtime = scope
	var resumed, private, allowOpen, loseReply atomic.Bool
	var sourceReads atomic.Int32
	endedAt := time.Now()
	sourcePath := "/api/v2/issues/" + take.Issue + "/workflow"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status, seq := "backlog", 2
		if resumed.Load() {
			status, seq = "todo", 3
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/issues":
			writeOutsideTaskTestJSON(t, w, []dispatch.IssueSummary{})
		case "GET /api/v1/issues/" + custodyTestIssue + "/events":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `[{"id":%[1]d,"seq":%[1]d,"type":"issue.updated","issue_key":%[2]q,
				"actor":{"kind":"user","id":"alice"},"payload":{"key":%[2]q,"status":%[3]q,"changed":["status"]}}]`, seq, custodyTestIssue, status)
		case "GET /api/v2/issues/" + custodyTestIssue + "/workflow":
			writeOutsideTaskTestJSON(t, w, dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Revision: int64(seq), Open: true, Status: status, Labeled: true})
		case "GET " + sourcePath:
			sourceReads.Add(1)
			if private.Load() {
				http.Error(w, "source issue is private", http.StatusNotFound)
				return
			}
			snapshot := outsideBeforeReservationSnapshot(take, true)
			check := dispatch.WorkflowTask{ID: "check", Role: "tester"}
			snapshot.Plan.Tasks = append(snapshot.Plan.Tasks, check)
			snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: check.ID, Key: other.key, Role: check.Role,
				Attempt: other.attempt, TeamRun: take.TeamRun, ReadinessRevision: second.ReadinessRevision, LaunchReady: true})
			snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1}}
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: other.attempt, Task: check.ID, TaskKey: other.key,
				Definition: check, TeamIssue: custodyTestIssue, TeamProject: "LEGION", TeamRun: take.TeamRun, Current: true})
			for i, g := range grants {
				slot, attempt := &snapshot.Tasks[i], &snapshot.Attempts[i]
				if g.opened.Load() {
					slot.Attempt, slot.TeamRun, slot.Ready, slot.LaunchReady = "", "", true, false
					slot.ReleaseID = g.closed.Load().ReleaseID
					attempt.Current = false
					for i := range attempt.Launches {
						attempt.Launches[i].Retired = true
					}
				} else if closed := g.closed.Load(); closed != nil {
					slot.ClosedAt, slot.ReleaseID, slot.LaunchReady = closed.ClosedAt, closed.ReleaseID, false
				}
			}
			slices.Reverse(snapshot.Tasks)
			writeOutsideTaskTestJSON(t, w, snapshot)
		default:
			for _, g := range grants {
				path := "/api/v2/issues/" + take.Issue + "/tasks/" + g.key + "/release/"
				switch r.Method + " " + r.URL.Path {
				case "POST " + path + "close":
					var request dispatch.TaskReleaseClose
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Attempt != g.attempt ||
						request.TeamRun != take.TeamRun || request.ReleaseID == "" {
						t.Errorf("Close %s used the wrong grant: %+v, %v", g.key, request, err)
						w.WriteHeader(http.StatusConflict)
						return
					}
					census := make([]dispatch.TaskLaunchEnd, len(g.ended))
					for i, end := range g.ended {
						census[i] = dispatch.TaskLaunchEnd{Attempt: end.Attempt, Number: end.Number}
					}
					g.closed.CompareAndSwap(nil, &dispatch.TaskRelease{Task: g.key, ReleaseID: request.ReleaseID, ClosedAt: &endedAt, Launches: census})
					writeOutsideTaskTestJSON(t, w, g.closed.Load())
					return
				case "POST " + path + "open":
					var request dispatch.TaskReleaseOpen
					closed := g.closed.Load()
					err := json.NewDecoder(r.Body).Decode(&request)
					if err != nil || closed == nil || request.ReleaseID != closed.ReleaseID || request.TeamRun != take.TeamRun ||
						request.Ended == nil || !slices.Equal(request.Ended, g.ended) {
						t.Errorf("Open %s did not attest its exact Close and ended launches: %+v, %v", g.key, request, err)
						w.WriteHeader(http.StatusConflict)
						return
					}
					if g == first {
						saved, err := st.ReadTaskLaunch(r.Context(), identity, take.TeamRun)
						if err != nil || saved.EndedAt == nil || saved.BindingID != launch.BindingID {
							t.Errorf("Open %s arrived before its exact launch end was durable: %+v, %v", g.key, saved, err)
							w.WriteHeader(http.StatusConflict)
							return
						}
					}
					if g == first && !allowOpen.Load() {
						http.Error(w, "release acknowledgement unavailable", http.StatusServiceUnavailable)
						return
					}
					g.opened.Store(true)
					if g == first && loseReply.Swap(false) {
						http.Error(w, "the Open committed but its reply was lost", http.StatusServiceUnavailable)
						return
					}
					writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: g.key, ReleaseID: closed.ReleaseID, Launches: []dispatch.TaskLaunchEnd{}})
					return
				}
			}
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", projectID: rig.project, outbox: &outbox{supervisor: rig.sup}, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return work.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	work.taskIssues = queue
	reconcile := func(seq int64) error {
		return queue.reconcile(ctx, intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: seq, Event: seq})
	}
	checkStop := func(want string, wantProcessed bool) {
		t.Helper()
		var stoppedBy string
		var processed bool
		if err := st.Pool().QueryRow(ctx, `select stopped_by, exists (
			select 1 from processed_events where source = 'dispatch' and event_id = $2)
			from issues where key = $1`, custodyTestIssue, intake.DispatchEventID(3)).Scan(&stoppedBy, &processed); err != nil ||
			stoppedBy != want || processed != wantProcessed {
			t.Fatalf("stopped_by = %q, resume event processed = %t, error = %v, want %q/%t", stoppedBy, processed, err, want, wantProcessed)
		}
	}
	hideSource := func() int32 {
		t.Helper()
		private.Store(true)
		before := sourceReads.Load()
		if _, err := client.WorkflowSnapshot(ctx, take.Issue); !dispatch.Missing(err) || sourceReads.Load() != before+1 {
			t.Fatalf("independent read of private source %s did not receive its HTTP 404: %v", take.Issue, err)
		}
		return sourceReads.Load()
	}
	checkFence := func(reason string) {
		t.Helper()
		before := hideSource()
		if err := reconcile(3); !dispatch.Missing(err) || sourceReads.Load() <= before {
			t.Fatalf("%s: resume got %v, want the private source's 404", reason, err)
		}
		checkStop(custodyTestIssue, false)
		private.Store(false)
	}

	if err := reconcile(2); err != nil {
		t.Fatal(err)
	}
	checkStop(custodyTestIssue, false)
	if !slices.Contains(queue.outsideOfTeam(custodyTestIssue), take.Issue) {
		t.Fatal("the stop did not retain the source's routing link")
	}
	row := record.OutboxRow{Issue: custodyTestIssue}
	if err := work.releaseExecutingTeamTasks(ctx, row, true); !errors.Is(err, unprovedScope) ||
		first.closed.Load() == nil || first.opened.Load() || !other.opened.Load() {
		t.Fatalf("expected Dispatch to acknowledge only the other grant's Open: %v", err)
	}
	resumed.Store(true)
	checkFence("another same-source grant has Close but no process end or Open")

	scopeEnded = true
	var unavailable *dispatch.Error
	if err := work.releaseExecutingTeamTasks(ctx, row, false); !errors.As(err, &unavailable) ||
		unavailable.Status != http.StatusServiceUnavailable || first.opened.Load() {
		t.Fatalf("expected Dispatch to refuse the exact Open even after the process ended: %v", err)
	}
	saved, err := st.ReadTaskLaunch(ctx, identity, take.TeamRun)
	if err != nil || saved.EndedAt == nil || saved.BindingID != launch.BindingID || saved.ProcessGeneration != 1 {
		t.Fatalf("the first grant's exact launch has no durable end: %+v, %v", saved, err)
	}
	checkFence("another same-source grant has Close and a durable process end but no acknowledged Open")
	if err := reconcile(3); err == nil || !strings.Contains(err.Error(), "waits for its task custody to be released") {
		t.Fatalf("resume with a readable closed grant whose exact process ended must wait for Open: %v", err)
	}
	checkStop(custodyTestIssue, false)

	allowOpen.Store(true)
	loseReply.Store(lost)
	err = work.releaseExecutingTeamTasks(ctx, row, false)
	if !first.opened.Load() || first.closed.Load().ReleaseID == other.closed.Load().ReleaseID {
		t.Fatalf("expected Dispatch to commit the first grant's distinct exact Open: %v", err)
	}
	if lost {
		var failure *dispatch.Error
		if !errors.As(err, &failure) || failure.Status != http.StatusServiceUnavailable {
			t.Fatalf("the committed Open must lose its reply: %v", err)
		}
		current, err := client.WorkflowSnapshot(ctx, take.Issue)
		if err != nil || !slices.ContainsFunc(current.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Key == take.Task && slot.Attempt == "" && slot.ClosedAt == nil && slot.ReleaseID == first.closed.Load().ReleaseID
		}) {
			t.Fatalf("the readable source does not prove that the exact Open committed: %v", err)
		}
		if err := work.releaseExecutingTeamTasks(ctx, row, false); err != nil {
			t.Fatalf("retry the release from its readable source: %v", err)
		}
	} else if err != nil {
		t.Fatalf("expected Dispatch to acknowledge the first grant's exact Open: %v", err)
	}
	before := hideSource()
	if err := reconcile(3); err != nil || sourceReads.Load() != before {
		t.Fatalf("resume after both exact Opens returned %v and made %d private source reads, want no error or source read",
			err, sourceReads.Load()-before)
	}
	checkStop("", true)
}
