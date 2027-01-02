package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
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
	return newOutsideTakeOf(t, "default/build")
}

func newOutsideTakeOf(t *testing.T, task string) (*store.Store, store.SavedTaskTake) {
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
	take, err := st.ReserveOutsideTaskTake(ctx, custodyTestIssue, team, firstReservationSource, task, 7,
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

func TestJoinedInputMakesOnlyTheLocalReportedCheckerLaunchReady(t *testing.T) {
	t.Parallel()
	check := dispatch.WorkflowTask{ID: "check", Role: "tester", Needs: []string{"join"}, Attests: []string{"a", "b"}}
	slot := dispatch.WorkflowTaskSlot{ID: check.ID, Key: check.ID, Role: check.Role, Attempt: custodyTestAttempt, TeamRun: "team"}
	attempt := dispatch.WorkflowAttempt{
		ID: slot.Attempt, Task: check.ID, TaskKey: slot.Key, Definition: check, Current: true,
		TeamIssue: custodyTestIssue, TeamProject: "LEGION", TeamRun: slot.TeamRun, JoinedInputAttempt: "join",
		Report: &report.Receipt{ID: "original", Run: slot.Attempt, Launch: 1, Status: report.Accepted},
	}
	source := dispatch.WorkflowSnapshot{Issue: firstReservationSource, Project: "SOURCE", Open: true, Labeled: true, Status: "testing",
		Plan:  &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{check}},
		Tasks: []dispatch.WorkflowTaskSlot{slot}, Attempts: []dispatch.WorkflowAttempt{attempt}}
	if outsideTaskGraphSlot(source, slot, attempt).LaunchReady {
		t.Error("the reported outside checker became launch-ready for the joined input")
	}
	source.Issue, source.Project = attempt.TeamIssue, attempt.TeamProject
	local, _, _ := taskGraphInputs(source, taskIssueFacts{admitted: true}, slot.TeamRun, time.Now())
	if len(local.Slots) != 1 || !local.Slots[0].LaunchReady {
		t.Fatalf("the local checker must be ready to retire its previous launch, got %+v", local.Slots)
	}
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
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return w.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues = queue
	hint := intake.IssueHint{Issue: custodyTestIssue, Reload: true}
	// Spec R58: one slot serves one issue, including during waits. The team keeps its slot through its
	// wait while Dispatch holds the outside take, and still after Dispatch releases that take.
	check := func(when string) {
		t.Helper()
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatal(err)
		}
		var slotted, marked bool
		if err := st.Pool().QueryRow(ctx, `select exists (select 1 from slots where issue = i.key), i.released_for_wait_at is not null
			from issues i where key = $1`, custodyTestIssue).Scan(&slotted, &marked); err != nil || !slotted || marked {
			t.Fatalf("%s, after the team's wait: admitted slot = %t, released-for-wait = %t, error = %v, want true/false",
				when, slotted, marked, err)
		}
		assertOutsideBeforeReservation(t, st, take)
	}
	check("while Dispatch holds the outside take")
	released.Store(true)
	check("after Dispatch released the outside take")
}

const (
	outsideResumeBacklogEventID = 20917
	outsideResumeTodoEventID    = 20925
)

func serveOutsideResumeTeam(t *testing.T, w http.ResponseWriter, r *http.Request, resumed bool) bool {
	t.Helper()
	history := []struct {
		id           int64
		kind, status string
	}{
		{20901, "issue.created", "in_progress"},
		{outsideResumeBacklogEventID, "issue.updated", "backlog"},
		{outsideResumeTodoEventID, "issue.updated", "todo"},
	}
	if !resumed {
		history = history[:2]
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v2/issues":
		writeOutsideTaskTestJSON(t, w, dispatchtest.Page(r.URL.Query(), []any{}))
	case "GET /api/v2/issues/" + custodyTestIssue + "/events":
		query := r.URL.Query()
		after, err := strconv.Atoi(cmp.Or(query.Get("after"), "0"))
		limit, limitErr := strconv.Atoi(cmp.Or(query.Get("limit"), "200"))
		if err != nil || after < 0 || limitErr != nil || limit < 1 || limit > 200 {
			t.Errorf("invalid Dispatch event query %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return true
		}
		requestedID := query.Get("ids")
		page := []map[string]any{}
		for i, event := range history {
			seq := i + 1
			switch {
			case requestedID != "" && requestedID != strconv.FormatInt(event.id, 10):
				continue
			case requestedID == "" && seq <= after:
				continue
			}
			payload := map[string]any{"key": custodyTestIssue, "status": event.status}
			if event.kind == "issue.updated" {
				payload["changed"] = []string{"status"}
			}
			page = append(page, map[string]any{
				"id": event.id, "seq": seq, "type": event.kind, "issue_key": custodyTestIssue, "project": "LEGION",
				"actor": map[string]string{"kind": "user", "id": "alice"}, "payload": payload,
			})
		}
		writeOutsideTaskTestJSON(t, w, dispatchtest.Page(r.URL.Query(), page))
	case "GET /api/v2/issues/" + custodyTestIssue + "/workflow":
		writeOutsideTaskTestJSON(t, w, dispatch.WorkflowSnapshot{
			Issue: custodyTestIssue, Project: "LEGION", Revision: int64(len(history)), Open: true,
			Status: history[len(history)-1].status, Labeled: true,
		})
	default:
		return false
	}
	return true
}

func TestRecordedOutsideTakeFencesResumeBeforeFirstReservation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	var resumed, released atomic.Bool
	var sourceReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveOutsideResumeTeam(t, w, r, resumed.Load()) {
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + firstReservationSource + "/workflow":
			sourceReads.Add(1)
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
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot) error {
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
	read := func(revision, eventID int64) error {
		return queue.reconcile(ctx, intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: revision, Event: eventID})
	}
	check := func(want string, calls int32) {
		t.Helper()
		if held, err := st.IssueStopSource(ctx, custodyTestIssue); err != nil || held != want || applied.Load() != calls {
			t.Fatalf("stopped_by = %q, reconciled = %d, error = %v, want %q/%d", held, applied.Load(), err, want, calls)
		}
		assertOutsideBeforeReservation(t, st, take)
	}
	if err := read(2, outsideResumeBacklogEventID); err != nil {
		t.Fatal(err)
	}
	check(custodyTestIssue, 1)
	resumed.Store(true)
	before := sourceReads.Load()
	if err := read(3, outsideResumeTodoEventID); err == nil || err.Error() != "resume of "+custodyTestIssue+" waits for its task custody to be released" ||
		sourceReads.Load() <= before {
		t.Fatalf("resume with the recorded outside take still held before first reservation returned %v after %d source reads, want a custody refusal after reading the source",
			err, sourceReads.Load()-before)
	}
	check(custodyTestIssue, 1)
	released.Store(true)
	if err := read(3, outsideResumeTodoEventID); err != nil {
		t.Fatalf("replay the original resume after Dispatch released the exact outside take: %v", err)
	}
	check("", 2)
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
	var executionEnd atomic.Pointer[time.Time]
	var firstOpenCalls atomic.Int32
	var sourceReads atomic.Int32
	endedAt := time.Now()
	sourcePath := "/api/v2/issues/" + take.Issue + "/workflow"
	executionPath := "/api/v2/issues/" + take.Issue + "/runs/" + identity.Attempt + "/launches/1/execution"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveOutsideResumeTeam(t, w, r, resumed.Load()) {
			return
		}
		switch r.Method + " " + r.URL.Path {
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
		case "PUT " + executionPath:
			var input report.LaunchExecution
			saved, readErr := st.ReadTaskLaunch(r.Context(), identity, take.TeamRun)
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || readErr != nil || first.closed.Load() == nil ||
				input.TeamRun != take.TeamRun || input.BindingID != launch.BindingID || input.ExecutionModel != nil ||
				input.EndedAt != nil || input.ScopeEnd == nil || saved.ScopeEnd == nil ||
				input.ScopeEnd.Kind != report.TaskScopeStopped || input.ScopeEnd.Generation != 1 || !input.ScopeEnd.At.Equal(saved.ScopeEnd.At) {
				t.Errorf("scope end for the wrong binding or process: %+v, %v, saved %+v, %v", input, err, saved, readErr)
				w.WriteHeader(http.StatusConflict)
				return
			}
			if executionEnd.CompareAndSwap(nil, &input.ScopeEnd.At) {
				http.Error(w, "the execution end committed but its reply was lost", http.StatusServiceUnavailable)
				return
			}
			writeOutsideTaskTestJSON(t, w, report.LaunchExecutionReceipt{ScopeEnd: input.ScopeEnd})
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
					g.closed.CompareAndSwap(nil, &dispatch.TaskRelease{Task: g.key, ReleaseID: request.ReleaseID, ClosedAt: &endedAt,
						Launches: census, ScopeEndCensus: true})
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
						firstOpenCalls.Add(1)
						saved, err := st.ReadTaskLaunch(r.Context(), identity, take.TeamRun)
						if err != nil || saved.EndedAt == nil || saved.BindingID != launch.BindingID || executionEnd.Load() == nil {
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
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return work.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	work.taskIssues = queue
	reconcile := func(revision, eventID int64) error {
		return queue.reconcile(ctx, intake.IssueHint{Issue: custodyTestIssue, Kind: "issue.updated", Lifecycle: true, Revision: revision, Event: eventID})
	}
	checkStop := func(want string, wantProcessed bool) {
		t.Helper()
		var stoppedBy string
		var processed bool
		if err := st.Pool().QueryRow(ctx, `select stopped_by, exists (
			select 1 from processed_events where source = 'dispatch' and event_id = $2)
			from issues where key = $1`, custodyTestIssue, "dispatch-20925").Scan(&stoppedBy, &processed); err != nil ||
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
		if err := reconcile(3, outsideResumeTodoEventID); !dispatch.Missing(err) || sourceReads.Load() <= before {
			t.Fatalf("%s: resume got %v, want the private source's 404", reason, err)
		}
		checkStop(custodyTestIssue, false)
		private.Store(false)
	}

	if err := reconcile(2, outsideResumeBacklogEventID); err != nil {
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
	releaseID := first.closed.Load().ReleaseID
	var unavailable *dispatch.Error
	if err := work.releaseExecutingTeamTasks(ctx, row, false); !errors.As(err, &unavailable) ||
		unavailable.Status != http.StatusServiceUnavailable || first.opened.Load() || firstOpenCalls.Load() != 0 ||
		executionEnd.Load() == nil || first.closed.Load().ReleaseID != releaseID {
		t.Fatalf("the lost execution end reply should leave the original Close standing without any Open: %v", err)
	}
	saved, err := st.ReadTaskLaunch(ctx, identity, take.TeamRun)
	if err != nil || saved.EndedAt == nil || saved.BindingID != launch.BindingID || saved.ProcessGeneration != 1 ||
		saved.ScopeEnd == nil || !saved.ScopeEnd.At.Equal(*executionEnd.Load()) {
		t.Fatalf("the first grant's exact launch has no durable end: %+v, %v", saved, err)
	}
	checkFence("another same-source grant has Close and a durable process end but no acknowledged Open")
	if err := reconcile(3, outsideResumeTodoEventID); err == nil || first.opened.Load() || firstOpenCalls.Load() != 0 {
		t.Fatalf("resume acted before the readable closed grant was opened: %v", err)
	}
	checkStop(custodyTestIssue, false)

	allowOpen.Store(true)
	loseReply.Store(lost)
	err = work.releaseExecutingTeamTasks(ctx, row, false)
	if !first.opened.Load() || firstOpenCalls.Load() != 1 || first.closed.Load().ReleaseID != releaseID ||
		first.closed.Load().ReleaseID == other.closed.Load().ReleaseID {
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
	if err := reconcile(3, outsideResumeTodoEventID); err != nil || sourceReads.Load() != before {
		t.Fatalf("resume after both exact Opens returned %v and made %d private source reads, want no error or source read",
			err, sourceReads.Load()-before)
	}
	checkStop("", true)
}

func TestOutsideParkLeavesRetiredPredecessorToExactScopeSettlement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	worker, err := claim.NewToken("legion", custodyTestIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.AdmitTaskClaim(ctx, supervise.Claim{Token: worker, Issue: custodyTestIssue, Project: "legion", Tree: custodyTestIssue,
		Role: claim.RoleImplementer, State: supervise.StateLaunching, Generation: 1}); err != nil {
		t.Fatal(err)
	}
	const predecessor = "573d12f7-38bb-40f0-8485-242e6636f47a"
	prior, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: predecessor, Launch: 1}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: worker, Incarnation: runtime.SandboxIncarnation("team-pod", 1),
		Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "team", PodUID: "team-pod",
			Container: runtime.IssuePodContainer, Generation: 1, TaskRepository: "example/project"}}
	if err := st.BindTaskProcessAt(ctx, prior, loc); err != nil {
		t.Fatal(err)
	}
	prior, err = st.ReadTaskLaunch(ctx, prior.TaskLaunch, take.TeamRun)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now()
	if err := st.RecordObservedTaskExit(ctx, prior, runtime.Observation{Locator: loc, Kind: runtime.NotRecordedProcess, At: at}); err != nil {
		t.Fatal(err)
	}
	parked, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: take.Issue, Task: take.Task, Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, worker)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EndUnstartedTaskLaunch(ctx, parked); err != nil {
		t.Fatal(err)
	}
	if parked, err = st.ReadTaskLaunch(ctx, parked.TaskLaunch, parked.TeamRun); err != nil || parked.ScopeEnd == nil {
		t.Fatalf("the parked launch has no not-started end: %+v, %v", parked, err)
	}
	snapshot := outsideBeforeReservationSnapshot(take, true)
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1}}
	old := snapshot.Attempts[0]
	old.ID, old.Current, old.Launches = predecessor, false, []dispatch.WorkflowLaunch{{Number: 1, Retired: true}}
	snapshot.Attempts = append(snapshot.Attempts, old)
	var closes, handbacks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + take.Issue + "/workflow":
			writeOutsideTaskTestJSON(t, w, snapshot)
		case "PUT /api/v2/issues/" + take.Issue + "/runs/" + parked.Attempt + "/launches/1/execution":
			var input report.LaunchExecution
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.BindingID != parked.BindingID ||
				input.ScopeEnd == nil || input.ScopeEnd.Kind != report.TaskScopeNotStarted {
				t.Errorf("recorded another end for the parked launch: %+v, %v", input, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			writeOutsideTaskTestJSON(t, w, report.LaunchExecutionReceipt{ScopeEnd: input.ScopeEnd})
		case "POST /api/v2/issues/" + take.Issue + "/tasks/" + take.Task + "/release/open":
			var input dispatch.TaskReleaseOpen
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.HandBack == nil || input.HandBack.Attempt != parked.Attempt ||
				input.HandBack.BindingID != parked.BindingID || input.TeamRun != take.TeamRun {
				t.Errorf("the pre-bind path sent an open that is not the hand back of the parked launch: %+v, %v", input, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			// Dispatch holds the retired predecessor without a recorded end, so it refuses to give the task back.
			handbacks.Add(1)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusConflict)
			_, _ = fmt.Fprint(w, `{"code":"TASK_HANDBACK_MISMATCH","error":"a retired launch of the team has no recorded end"}`)
		case "POST /api/v2/issues/" + take.Issue + "/tasks/" + take.Task + "/release/close":
			var input dispatch.TaskReleaseClose
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input.Attempt != parked.Attempt ||
				input.TeamRun != take.TeamRun || input.ReleaseID == "" {
				t.Errorf("Close used another grant: %+v, %v", input, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			closes.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: take.Task, ReleaseID: input.ReleaseID, ClosedAt: &at,
				Launches:          []dispatch.TaskLaunchEnd{{Attempt: parked.Attempt, Number: parked.Launch}},
				RetiredWithoutEnd: []dispatch.TaskLaunchEnd{{Attempt: predecessor, Number: prior.Launch}}, ScopeEndCensus: true})
		default:
			t.Errorf("the pre-bind path sent %s %s before exact scope settlement", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{bootStore: st, dispatch: client, dispatchProject: "LEGION"}
	if err := work.releaseUnstartedOutsideTasks(ctx, client, custodyTestIssue, []store.SavedTaskLaunch{parked}); err != nil ||
		handbacks.Load() != 1 || closes.Load() != 1 {
		t.Fatalf("park must retain the standing Close for exact predecessor settlement: %d hand backs, %d closes, error %v",
			handbacks.Load(), closes.Load(), err)
	}
}

// The release of an outside team's task on a closed source issue proves the team's end and frees
// the team, but Dispatch keeps the task closed. Once the source issue opens again, the team's daemon
// opens the task it released, once.
func TestAnOutsideTaskReleasedOnAClosedSourceOpensOnceTheSourceOpens(t *testing.T) {
	t.Parallel()
	t.Run("closed at the snapshot", func(t *testing.T) { checkOutsideTaskReopensAfterSourceClose(t, false) })
	t.Run("closed between the snapshot and the open", func(t *testing.T) { checkOutsideTaskReopensAfterSourceClose(t, true) })
}

func checkOutsideTaskReopensAfterSourceClose(t *testing.T, closesDuringRelease bool) {
	t.Helper()
	ctx := t.Context()
	st, take := newOutsideBeforeReservation(t)
	var sourceOpen atomic.Bool
	sourceOpen.Store(closesDuringRelease)
	var closed atomic.Pointer[dispatch.TaskRelease]
	var opens atomic.Int32
	var refusals atomic.Int32
	snapshot := func() dispatch.WorkflowSnapshot {
		source := outsideBeforeReservationSnapshot(take, true)
		source.Open = sourceOpen.Load()
		if release := closed.Load(); release != nil {
			source.Tasks[0].ClosedAt, source.Tasks[0].ReleaseID = release.ClosedAt, release.ReleaseID
			if opens.Load() != 0 {
				source.Tasks[0].ClosedAt, source.Tasks[0].Attempt, source.Tasks[0].TeamRun = nil, "", ""
				source.Attempts[0].Current = false
			}
		}
		return source
	}
	path := "/api/v2/issues/" + take.Issue + "/tasks/" + take.Task + "/release/"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + take.Issue + "/workflow":
			writeOutsideTaskTestJSON(t, w, snapshot())
		case "POST " + path + "close":
			var request dispatch.TaskReleaseClose
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Attempt != custodyTestAttempt || request.TeamRun != take.TeamRun {
				t.Errorf("Close used the wrong grant: %+v, %v", request, err)
				w.WriteHeader(http.StatusConflict)
				return
			}
			at := time.Now()
			if closed.CompareAndSwap(nil, &dispatch.TaskRelease{Task: take.Task, ReleaseID: request.ReleaseID, ClosedAt: &at,
				Launches: []dispatch.TaskLaunchEnd{}, ScopeEndCensus: true}) {
				sourceOpen.Store(false)
			}
			writeOutsideTaskTestJSON(t, w, closed.Load())
		case "POST " + path + "open":
			if !sourceOpen.Load() {
				refusals.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": dispatch.IssueClosedCode, "error": "the issue is closed"})
				return
			}
			opens.Add(1)
			writeOutsideTaskTestJSON(t, w, dispatch.TaskRelease{Task: take.Task, ReleaseID: closed.Load().ReleaseID, Launches: []dispatch.TaskLaunchEnd{}})
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
		dispatchProject: "LEGION", log: quietLogger(), now: time.Now, life: ctx}
	reopened := make(chan struct{})
	applied := make(chan error, 1)
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot) error {
		err := work.applyOutsideTasks(ctx, current, client, nil)
		applied <- err
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.ready = reopened
	work.taskIssues = queue
	if err := work.releaseExecutingTeamTasks(ctx, record.OutboxRow{Issue: custodyTestIssue}, true); err != nil || closed.Load() == nil || opens.Load() != 0 {
		t.Fatalf("the team's stop on a closed source = %v, closed %v, %d opens; want the close and no open", err, closed.Load(), opens.Load())
	}
	var wantRefusals int32
	if closesDuringRelease {
		wantRefusals = 1
	}
	if got := refusals.Load(); got != wantRefusals {
		t.Fatalf("Dispatch refused %d opens while closed, want %d", got, wantRefusals)
	}
	queue.mu.Lock()
	queued := queue.issues[take.Issue] != nil
	queue.mu.Unlock()
	if !queued {
		t.Fatal("the release did not queue a reread of its outside source")
	}
	if sources, err := st.UnreleasedOutsideTaskSources(ctx, custodyTestIssue, take.TeamRun); err != nil || len(sources) != 0 {
		t.Fatalf("the team still owes a release to %v (%v) after its end was proved", sources, err)
	}
	if err := work.applyOutsideTasks(ctx, snapshot(), client, nil); err != nil || opens.Load() != 0 {
		t.Fatalf("a read of the closed source = %v with %d opens, want none", err, opens.Load())
	}
	sourceOpen.Store(true)
	close(reopened)
	select {
	case err := <-applied:
		if err != nil {
			t.Fatalf("the queued read of the reopened source failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the queued read did not reconcile the reopened source")
	}
	if opens.Load() != 1 {
		t.Fatalf("the queued read made %d opens of the released task, want 1", opens.Load())
	}
	if err := work.applyOutsideTasks(ctx, snapshot(), client, nil); err != nil {
		t.Fatalf("a second read of the open source: %v", err)
	}
	if opens.Load() != 1 {
		t.Fatalf("the open source's task the stopped team released has %d opens, want 1", opens.Load())
	}
}
