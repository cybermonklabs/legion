package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func settledTaskSnapshot(project, issue string) dispatch.WorkflowSnapshot {
	return dispatch.WorkflowSnapshot{
		Issue: issue, Project: project, Revision: 10, Status: "in_progress", Open: true, Labeled: true,
		Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{
			{ID: "implement", Role: "implementer"}, {ID: "test", Role: "tester"}, {ID: "retro", Role: "retro"},
			{ID: "cancelled", Role: "reviewer"},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "implement", Key: "code", Role: "implementer", Attempt: "attempt-implementation"},
			{ID: "test", Key: "test", Role: "tester", Attempt: "attempt-test"},
			{ID: "retro", Key: "retro", Role: "retro", Attempt: "attempt-retro"},
			{ID: "cancelled", Key: "cancelled", Role: "reviewer", Cancelled: true},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "attempt-implementation", Task: "implement", TaskKey: "code", Current: true,
				Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "implementation-result", Status: report.Applied}},
			{ID: "attempt-test", Task: "test", TaskKey: "test", Current: true,
				Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "test-result", Status: report.Accepted}},
			{ID: "attempt-retro", Task: "retro", TaskKey: "retro", Current: true},
		},
		People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{
			{TaskKey: new("retro"), Attempt: new("attempt-retro"), Current: true},
			{TaskKey: new("test"), Attempt: new("superseded-test-attempt"), Current: true},
			{TaskKey: new("test"), Attempt: new("attempt-test"), Current: true, AcknowledgedEventID: new(int64(6))},
		}},
	}
}

func TestSettledTaskSnapshotRequestsItsVerifiedClose(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-208"
	const path = "/api/v2/issues/" + issue
	settled := func() dispatch.WorkflowSnapshot { return settledTaskSnapshot(project, issue) }

	var mu sync.Mutex
	snapshot := settled()
	var closeRequests []dispatch.CloseRequest
	closeStatus, closeCode := http.StatusOK, ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == path+"/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case req.Method == http.MethodPost && req.URL.Path == path+"/close":
			var request dispatch.CloseRequest
			if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
				t.Errorf("read the close request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			closeRequests = append(closeRequests, request)
			w.WriteHeader(closeStatus)
			if closeStatus == http.StatusOK {
				_ = json.NewEncoder(w).Encode(dispatch.CloseRecord{Issue: issue, RequestID: request.RequestID,
					ExpectedRevision: request.ExpectedRevision, Outcome: "closed", Revision: request.ExpectedRevision + 1})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]string{"code": closeCode, "error": "Dispatch fixture refusal"})
			}
		default:
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	st := openOutboxStore(t, isolatedOutboxPool(t))
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: project,
		log: quietLogger(), requestClose: client.RequestClose}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot) error {
		return work.applyTaskSnapshot(ctx, current, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	read := func(current dispatch.WorkflowSnapshot, revision int64, status int, code string) error {
		mu.Lock()
		snapshot, closeStatus, closeCode = current, status, code
		mu.Unlock()
		return queue.reconcile(t.Context(), intake.IssueHint{Issue: issue, Revision: revision, Reload: true})
	}
	requests := func() []dispatch.CloseRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]dispatch.CloseRequest(nil), closeRequests...)
	}
	withMerger := func(s *dispatch.WorkflowSnapshot) {
		const merger = "generated/merger/1/code"
		s.Attempts[0].Delivered = true
		s.Tasks = append(s.Tasks, dispatch.WorkflowTaskSlot{
			ID: merger, Key: merger, Role: "merger", Serves: new("code"), Attempt: custodyTestAttempt, TeamRun: "team",
		})
		s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{
			ID: custodyTestAttempt, Task: merger, TaskKey: merger, Current: true, TeamRun: "team",
			Inputs:   []dispatch.WorkflowInput{{Attempt: "attempt-implementation"}},
			Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "original-merger"}},
		})
	}
	cancelEveryTask := func(s *dispatch.WorkflowSnapshot) {
		s.Plan = &dispatch.WorkflowPlan{ID: "owner-plan", Source: "owner", ArtifactID: new("plan-document"),
			Version: new(2), Tasks: []dispatch.WorkflowTask{}}
		s.Tasks = []dispatch.WorkflowTaskSlot{
			{ID: "implement", Key: "code", Cancelled: true, CancelReason: new("the protected delivery stands")},
			{ID: "test", Key: "test", Cancelled: true, CancelReason: new("agreed checks are still required")},
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*dispatch.WorkflowSnapshot)
	}{
		{"unselected", func(s *dispatch.WorkflowSnapshot) { s.Plan = nil }},
		{"empty plan", func(s *dispatch.WorkflowSnapshot) { s.Plan.Tasks = nil }},
		{"bare empty owner plan", func(s *dispatch.WorkflowSnapshot) {
			s.Plan = &dispatch.WorkflowPlan{ID: "owner-plan", Source: "owner", Tasks: []dispatch.WorkflowTask{}}
			s.Tasks = nil
		}},
		{"only cancelled work", func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].Cancelled, s.Tasks[1].Cancelled = true, true }},
		{"unstarted", func(s *dispatch.WorkflowSnapshot) { s.Tasks[0].Attempt = "" }},
		{"active", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Report, s.Attempts[0].PassStands = nil, false }},
		{"current pass without required delivery", func(s *dispatch.WorkflowSnapshot) {
			s.Plan.Tasks[0].Merges = new(true)
		}},
		{"implicit merge with unresolved delivery", func(s *dispatch.WorkflowSnapshot) {
			s.Tasks[0].DeliveryReady = new(false)
			s.Attempts[0].Delivered = true
		}},
		{"check waiting", func(s *dispatch.WorkflowSnapshot) {
			s.Attempts[1].Decision, s.Attempts[1].PassStands = "waiting", false
		}},
		{"the confirmed merger still owes its report", withMerger},
		{"every task cancelled while the confirmed merger still owes its report", func(s *dispatch.WorkflowSnapshot) {
			cancelEveryTask(s)
			withMerger(s)
		}},
		{"current task wait unresolved", func(s *dispatch.WorkflowSnapshot) {
			s.People.Waits = append(s.People.Waits, dispatch.WorkflowWait{TaskKey: new("test"), Attempt: new("attempt-test"), Current: true})
		}},
		{"bound child still active", func(s *dispatch.WorkflowSnapshot) {
			s.Tasks[0].Child = &dispatch.WorkflowIssueState{Issue: "LEGION-209", Status: "in_progress", Open: true}
		}},
		{"not the current attempt", func(s *dispatch.WorkflowSnapshot) { s.Attempts[0].Current = false }},
		{"missing selected slot", func(s *dispatch.WorkflowSnapshot) { s.Tasks = s.Tasks[1:] }},
	} {
		current := settled()
		tc.change(&current)
		if err := read(current, 10, http.StatusOK, ""); err != nil || len(requests()) != 0 {
			t.Fatalf("%s: error %v, close requests %+v, want no close request", tc.name, err, requests())
		}
	}
	if err := read(settled(), 11, http.StatusOK, ""); err == nil || len(requests()) != 0 {
		t.Fatalf("stale snapshot: error %v, close requests %+v, want the worker to wait for revision 11", err, requests())
	}

	if err := read(settled(), 10, http.StatusServiceUnavailable, "UNAVAILABLE"); err == nil || len(requests()) != 1 {
		t.Fatalf("settled revision during outage: error %v, close requests %+v, want one request and a retry", err, requests())
	}
	if err := read(settled(), 10, http.StatusConflict, dispatch.CloseRevisionStale); err != nil {
		t.Fatalf("Dispatch's recorded stale refusal should settle this read: %v", err)
	}
	lostStanding := settled()
	lostStanding.Revision = 11
	lostStanding.Attempts[1].PassStands = false
	if err := read(lostStanding, 11, http.StatusOK, ""); err != nil || len(requests()) != 2 {
		t.Fatalf("after required standing was lost: error %v, close requests %+v, want no new request", err, requests())
	}
	ready := settled()
	ready.Revision = 12
	ready.Plan.Tasks[0].Merges = new(true)
	ready.Attempts[0].Delivered = true
	ready.Tasks[0].DeliveryReady = new(true)
	if err := read(ready, 12, http.StatusConflict, "CLOSE_CHILD_OPEN"); err != nil {
		t.Fatalf("Dispatch's recorded refusal should settle this read: %v", err)
	}
	ready.Revision = 13
	ready.Tasks[0].Child = &dispatch.WorkflowIssueState{Issue: "LEGION-209", Status: "done"}
	ready.Tasks[0].Attempt = ""
	ready.Tasks[0].Ready = true
	if err := read(ready, 13, http.StatusOK, ""); err != nil {
		t.Fatalf("Dispatch could not close when the next revision was settled: %v", err)
	}
	ready.Status, ready.Open, ready.Revision = "done", false, 14
	if err := read(ready, 14, http.StatusOK, ""); err != nil {
		t.Fatalf("read Dispatch's committed close: %v", err)
	}
	got := requests()
	if len(got) != 4 || got[0].ExpectedRevision != 10 || got[0] != got[1] || got[2].ExpectedRevision != 12 || got[3].ExpectedRevision != 13 ||
		got[0].RequestID == got[2].RequestID || got[2].RequestID == got[3].RequestID || got[0].RequestID == got[3].RequestID {
		t.Fatalf("close requests %+v, want a stable retry at 10 and new IDs at 12 and 13", got)
	}
	for _, request := range got {
		if _, err := uuid.Parse(request.RequestID); err != nil {
			t.Fatalf("close request has invalid ID %q: %v", request.RequestID, err)
		}
	}
	cancelled := settled()
	cancelEveryTask(&cancelled)
	cancelled.Attempts = nil
	cancelled.Revision = 15
	if err := read(cancelled, 15, http.StatusConflict, "CLOSE_CHECK_PENDING"); err != nil || len(requests()) != 5 {
		t.Fatalf("all tasks cancelled with an agreed pending check: error %v, close requests %+v, want Dispatch to reconsider", err, requests())
	}
	cancelled.Revision = 16
	if err := read(cancelled, 16, http.StatusOK, ""); err != nil {
		t.Fatal(err)
	}
	got = requests()
	if len(got) != 6 || got[4].ExpectedRevision != 15 || got[5].ExpectedRevision != 16 || got[4].RequestID == got[5].RequestID {
		t.Fatalf("close requests after all tasks were cancelled = %+v, want one at each of the new evidence revisions", got)
	}
	for i, completed := range []bool{true, false} {
		snapshot := settled()
		withMerger(&snapshot)
		snapshot.Revision = int64(17 + i)
		merger := &snapshot.Attempts[len(snapshot.Attempts)-1]
		if completed {
			merger.Report = &report.Receipt{ID: "merge-receipt", Status: report.Accepted}
		} else {
			merger.Launches[0].EndedAt = new(time.Now())
		}
		if err := read(snapshot, snapshot.Revision, http.StatusOK, ""); err != nil || len(requests()) != 7+i {
			t.Fatalf("completed=%t: close requests %+v, error %v, want closing to proceed", completed, requests(), err)
		}
	}

	released := settled()
	released.Revision = 19
	released.Plan.Tasks[0].Merges = new(true)
	released.Tasks[0].Attempt = ""
	released.Tasks[0].DeliveryReady = new(true)
	released.Attempts[0].Current = false
	released.Attempts[0].Delivered = true
	released.Attempts = append(released.Attempts, dispatch.WorkflowAttempt{
		ID: "different-old-result", Task: "implement", TaskKey: "code", Decision: "pass",
		Report: &report.Receipt{ID: "different-old-report", Status: report.Historical},
	})
	current := released
	current.Tasks = slices.Clone(released.Tasks)
	current.Attempts = append(slices.Clone(released.Attempts), dispatch.WorkflowAttempt{
		ID: "later-planner", Task: "implement", TaskKey: "code", Current: true,
	})
	current.Tasks[0].Attempt = "later-planner"
	if err := read(current, 19, http.StatusOK, ""); err != nil || len(requests()) != 8 {
		t.Fatalf("later task still holds custody: error %v, close requests %+v, want no new request", err, requests())
	}
	released.Revision = 20
	if err := read(released, 20, http.StatusOK, ""); err != nil || len(requests()) != 9 {
		t.Fatalf("released task with a selected delivered result: error %v, close requests %+v, want one new request", err, requests())
	}
}

func TestImportedHistoricalGapRequestsCloseWithoutGivingTheGapAResult(t *testing.T) {
	t.Parallel()
	const project, issue, plan = "LEGION", "LEGION-208", "c19ac075-6452-4a80-8ec3-d9d514ac9474"
	const repo, head, merge = "example/work", "d522e40000000000000000000000000000000000", "e322e40000000000000000000000000000000000"
	const release = "cd7e6d35-1dcb-445d-be79-92ab71953de7"
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"stopped historical acceptance", true},
		{"generation two historical acceptance", true},
		{"reportless finalized work", true},
		{"reportless work with different finalization", false},
		{"reportless work without finalization", false},
		{"different generation", false},
		{"generation two gap below open generation four work", false},
		{"different plan version", false},
		{"original person stop", false},
		{"later person stop", false},
		{"missing import release", false},
		{"live custody", false},
		{"open pull", false},
		{"intermediate merge", false},
		{"different repository", false},
		{"different merged commit", false},
		{"ambiguous delivery", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			version := 2
			legacyGeneration := int64(7)
			reportless := strings.HasPrefix(tc.name, "reportless ")
			switch {
			case reportless:
				legacyGeneration = 1
			case strings.HasPrefix(tc.name, "generation two "):
				legacyGeneration = 2
			}
			generation := legacyGeneration
			snapshot := settledTaskSnapshot(project, issue)
			snapshot.People = nil
			snapshot.Plan.ID, snapshot.Plan.Generation, snapshot.Plan.Version = plan, generation, &version
			snapshot.Plan.Tasks = snapshot.Plan.Tasks[:2]
			snapshot.Tasks, snapshot.Attempts = snapshot.Tasks[:2], snapshot.Attempts[:1]
			snapshot.Attempts[0].Delivered = true
			snapshot.Attempts[0].Report.Facts = report.Facts{
				Commit: head, Verdict: "pass", PullRequest: &report.ResultPullRequest{Repository: repo, Number: 41},
			}
			producer := &snapshot.Plan.Tasks[0]
			producer.BlockID, producer.Merges = "code", new(true)
			gap, gapPlace := &snapshot.Plan.Tasks[1], 4
			gap.Role = "acceptance"
			slot := &snapshot.Tasks[1]
			slot.Key, slot.Role, slot.Attempt, slot.ReleaseID = "default/test", gap.Role, "", release
			slot.ClosedAt = new(time.Unix(100, 0).UTC())
			snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: repo, Number: 41, Head: head, Merge: merge,
				RepositoryID: 81, PullID: 91, State: "merged", Base: "main", Protected: true}}
			old := store.LegacyTaskState{Task: "implement", BlockID: "code", Generation: legacyGeneration, State: "done", RunningKind: "merge",
				Branch: "old-branch", PlanVersion: new(version)}
			pull := legacyPullRequest{Repo: repo, Generation: legacyGeneration, Number: 41, Branch: old.Branch, HeadSHA: head,
				State: "merged", MergeSHA: merge, MergedAsOwn: true}
			source := legacyTaskWorkflow{LegacyTaskSource: store.LegacyTaskSource{Tasks: []store.LegacyTaskState{old}},
				PullRequests: []legacyPullRequest{pull}}
			source.Issue.Repo = repo
			stoppedReleases := map[string]string{slot.Key: release}
			switch tc.name {
			case "reportless finalized work", "reportless work with different finalization", "reportless work without finalization":
				snapshot.Attempts = nil
				snapshot.PullRequests[0].Repository = "example/other"
				source.PullRequests[0].Repo = snapshot.PullRequests[0].Repository
				snapshot.Tasks[0].Attempt, snapshot.Tasks[0].ReleaseID = "", uuid.NewString()
				snapshot.Tasks[0].ClosedAt = slot.ClosedAt
				stoppedReleases["code"] = snapshot.Tasks[0].ReleaseID
			case "different generation":
				snapshot.Plan.Generation = 8
			case "generation two gap below open generation four work":
				generation, snapshot.Plan.Generation = 4, 4
				snapshot.Attempts[0].PassStands, snapshot.Attempts[0].Delivered = false, false
			case "different plan version":
				snapshot.Plan.Version = new(3)
			case "original person stop":
				source.Tasks[0].State, source.Tasks[0].Position = "stopped", gapPlace
			case "later person stop":
				slot.ReleaseID = uuid.NewString()
			case "missing import release":
				stoppedReleases = nil
			case "live custody":
				slot.Attempt = "a-later-attempt"
			case "open pull":
				snapshot.PullRequests[0].State = "open"
			case "intermediate merge":
				snapshot.PullRequests[0].Protected = false
			case "different repository":
				snapshot.PullRequests[0].Repository = "example/other"
			case "different merged commit":
				snapshot.PullRequests[0].Merge = head
			case "ambiguous delivery":
				other := pull
				other.Number++
				source.PullRequests = append(source.PullRequests, other)
			}
			st := openOutboxStore(t, isolatedOutboxPool(t))
			if reportless && tc.name != "reportless work without finalization" {
				finalMerge := merge
				if tc.name == "reportless work with different finalization" {
					finalMerge = head
				}
				if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
					values ($1, $2, $1, 'Historical finalization', 'verifying', $3, 'in_progress', 'A', 1)`,
					issue, project, generation); err != nil {
					t.Fatal(err)
				}
				if _, err := st.Pool().Exec(ctx, `insert into production_checks
					(issue, project, tree, repo, pr_number, merge_sha, opened_at, bound_at, generation, task)
					values ($1, $2, $1, $3, $4, $5, clock_timestamp(), clock_timestamp(), $6, $7)`,
					issue, project, source.PullRequests[0].Repo, pull.Number, finalMerge, legacyGeneration, old.Task); err != nil {
					t.Fatal(err)
				}
			}
			definitions := []legacyTaskDefinition{
				{WorkflowTask: *producer, LegacyTask: "implement", Generation: legacyGeneration, Place: 1},
				{WorkflowTask: *gap, LegacyTask: "implement", Generation: legacyGeneration, Place: gapPlace},
			}
			tasks, err := json.Marshal(definitions)
			if err != nil {
				t.Fatal(err)
			}
			legacy, err := json.Marshal(source)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := json.Marshal(map[string]any{"import_id": bootStoreImportID, "plan_id": plan,
				"stopped_releases": stoppedReleases})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, `insert into task_workflow_imports
				(issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
				values ($1, $2, $3, $4, $5, $6, '{"plan":{"version":2}}', $7, clock_timestamp())`,
				issue, project, bootStoreImportID, generation, tasks, legacy, receipt); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var got []dispatch.CloseRequest
			server := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/api/v2/issues/"+issue+"/close" {
					t.Errorf("unexpected Dispatch request: %s %s", req.Method, req.URL.Path)
					res.WriteHeader(http.StatusNotFound)
					return
				}
				var closeReq dispatch.CloseRequest
				if err := json.NewDecoder(req.Body).Decode(&closeReq); err != nil {
					t.Errorf("read the Close request: %v", err)
				}
				mu.Lock()
				got = append(got, closeReq)
				mu.Unlock()
				res.Header().Set("Content-Type", "application/json")
				res.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(res).Encode(map[string]string{"code": "CLOSE_CHECK_PENDING", "error": "Production check is pending."})
			}))
			defer server.Close()
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
				dispatchProject: project, log: quietLogger(), requestClose: client.RequestClose}
			if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if tc.want && (len(got) != 1 || got[0].ExpectedRevision != snapshot.Revision) || !tc.want && len(got) != 0 {
				t.Fatalf("verified Close requests = %+v, want a request at revision %d: %t", got, snapshot.Revision, tc.want)
			}
		})
	}
}

type endedMergerDispatch struct {
	*deadWaitDispatch
}

func (d *endedMergerDispatch) PutTaskLaunchExecution(_ context.Context, _, _ string, number uint64, execution report.LaunchExecution) error {
	if execution.EndedAt != nil {
		d.f.snapshot.Attempts[0].Launches[number-1].EndedAt = execution.EndedAt
	}
	return nil
}

func (d *endedMergerDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	retirement, err := d.deadWaitDispatch.RetireReportLaunch(ctx, issue, attempt, number)
	if err == nil {
		d.f.snapshot.Attempts[0].Launches[number-1].Retired = true
	}
	return retirement, err
}

type endedMergerRig struct {
	*deadWaitRig
	closes int
}

func newEndedMergerRig(t *testing.T) *endedMergerRig {
	t.Helper()
	r := &endedMergerRig{deadWaitRig: newWaitRig(newSecondLaunch(t), false)}
	board := &endedMergerDispatch{deadWaitDispatch: r.board}
	r.w.dispatch, r.runner.dispatch = board, board
	r.w.requestClose = func(_ context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
		r.closes++
		return dispatch.CloseRecord{Issue: issue, RequestID: request.RequestID, Outcome: "closed"}, nil
	}
	merger := r.slot
	merger.Role, merger.Serves, merger.LaunchReady = "merger", new("code"), false
	r.snapshot.Attempts[0].Definition.Role = "merger"
	r.snapshot.Tasks = []dispatch.WorkflowTaskSlot{merger, {ID: "implement", Key: "code", Role: "implementer"}}
	r.snapshot.Plan = &dispatch.WorkflowPlan{ID: "owner-plan", Source: "owner", ArtifactID: new("plan-document"), Version: new(1),
		Tasks: []dispatch.WorkflowTask{{ID: "implement", Role: "implementer", Merges: new(true)}}}
	return r
}

func (r *endedMergerRig) dropsTask(kept ...dispatch.WorkflowTask) {
	r.snapshot.Tasks[1].Cancelled, r.snapshot.Tasks[1].CancelReason = true, new("the issue needs no change")
	r.snapshot.Plan.Version, r.snapshot.Plan.Tasks = new(2), append([]dispatch.WorkflowTask{}, kept...)
}

func (r *endedMergerRig) passedTask() dispatch.WorkflowTask {
	r.snapshot.Tasks = append(r.snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: "test", Key: "test", Role: "tester", Attempt: "attempt-test"})
	r.snapshot.Attempts = append(r.snapshot.Attempts, dispatch.WorkflowAttempt{ID: "attempt-test", Task: "test", TaskKey: "test", Current: true,
		Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "test-result", Status: report.Accepted}})
	return dispatch.WorkflowTask{ID: "test", Role: "tester"}
}

func (r *endedMergerRig) processGoes(displaced bool) {
	r.t.Helper()
	r.clock.advance(time.Second)
	r.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := r.m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *r.second.ProcessLocator, Kind: runtime.Gone, At: r.clock.Now(), Displaced: displaced}}); err != nil {
		r.t.Fatalf("observe the end of the merger's process: %v", err)
	}
}

func (r *endedMergerRig) tellsDispatch() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.ctx); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
}

func (r *endedMergerRig) saw(stage string, closes bool, retired ...uint64) {
	r.t.Helper()
	if r.closes > 0 != closes || !slices.Equal(r.board.retired, retired) {
		r.t.Fatalf("%s: the daemon asked for the close %d times and retired the launches %v, want a close: %t, and the retired launches %v",
			stage, r.closes, r.board.retired, closes, retired)
	}
	if got := r.starts(); got != 2 {
		r.t.Fatalf("%s: the merger started %d times, want the 2 starts from before", stage, got)
	}
}

func TestTheMergerOfADroppedTaskHoldsTheCloseUntilItsProcessEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]struct {
		process func(*endedMergerRig)
		retired []uint64
	}{
		"its pod is gone, and Dispatch has that end": {func(r *endedMergerRig) { r.processGoes(false); r.tellsDispatch() }, []uint64{1}},
		"its pod is gone":             {func(r *endedMergerRig) { r.processGoes(false) }, []uint64{1, 2}},
		"the daemon replaced its pod": {func(r *endedMergerRig) { r.processGoes(true) }, []uint64{1, 2}},
		"the daemon stopped it":       {func(r *endedMergerRig) { r.stops() }, []uint64{1, 2}},
	} {
		for plan, amend := range map[string]func(*endedMergerRig){
			"every task dropped": func(r *endedMergerRig) { r.dropsTask() },
			"one task kept":      func(r *endedMergerRig) { r.dropsTask(r.passedTask()) },
		} {
			t.Run(name+", "+plan, func(t *testing.T) {
				t.Parallel()
				r := newEndedMergerRig(t)
				amend(r)
				r.passes(2)
				r.saw("the merger works", false, 1)
				end.process(r)
				r.passes(3)
				r.saw("the merger's process has ended", true, end.retired...)
			})
		}
	}
}

func TestTheEndedMergerOfADroppedTaskWaitsForTheReportOnItsWay(t *testing.T) {
	t.Parallel()
	for end, process := range map[string]func(*endedMergerRig){
		"the daemon replaced its pod": func(r *endedMergerRig) { r.processGoes(true) },
		"the daemon stopped it":       func(r *endedMergerRig) { r.stops() },
	} {
		for name, tc := range map[string]struct {
			launcher launcherThatTells
			waits    int
		}{
			"its launcher sends a report": {launcherThatTells{unanswered: 1, known: true}, 3},
			"its launcher is away":        {launcherThatTells{}, 1},
		} {
			t.Run(end+", "+name, func(t *testing.T) {
				t.Parallel()
				r := newEndedMergerRig(t)
				queue, err := newTaskIssueQueue(r.w, issueReads{}, nil)
				if err != nil {
					t.Fatal(err)
				}
				r.w.taskIssues = queue
				run := store.TaskwayRun{Claim: r.second.Claim, Generation: r.second.ProcessGeneration}
				if err := r.w.bootStore.RecordTaskwayRun(r.ctx, run, r.clock.Now()); err != nil {
					t.Fatal(err)
				}
				r.dropsTask()
				process(r)
				launcher := &tc.launcher
				launcher.Runtime = r.rig.rt
				r.rig.sup.deps.Runtime = launcher
				r.passes(tc.waits)
				r.saw("a report can still arrive", false, 1)
				if !queue.owesRetry() {
					t.Error("the merger's launch stays open, and nobody looks at the issue again")
				}
				launcher.unanswered = 0
				r.passes(3)
				r.saw("no report can arrive", true, 1, 2)
			})
		}
	}
}

func TestTheEndedMergerOfAPlannedTaskKeepsItsLaunch(t *testing.T) {
	t.Parallel()
	r := newEndedMergerRig(t)
	r.processGoes(true)
	r.passes(3)
	r.saw("the plan still has the task that the merger serves", false, 1)
}

func TestARefusedSettledCloseTellsTheArchitectOncePerCause(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-208"
	const path = "/api/v2/issues/" + issue
	const notJoined = issue + " stays open: the result of task join holds the inputs of f1 and not of f2, which are not joined."
	var mu sync.Mutex
	snapshot := settledTaskSnapshot(project, issue)
	var closes int
	code, message := "", ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case req.Method == http.MethodGet && req.URL.Path == path+"/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case req.Method == http.MethodPost && req.URL.Path == path+"/close":
			closes++
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
		default:
			t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	pool := isolatedOutboxPool(t)
	st := openOutboxStore(t, pool)
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client, dispatchProject: project,
		log: quietLogger(), requestClose: client.RequestClose}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot) error {
		return work.applyTaskSnapshot(ctx, current, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	refuse := func(revision int64, refusal, why string) {
		t.Helper()
		mu.Lock()
		snapshot.Revision, code, message = revision, refusal, why
		mu.Unlock()
		if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue, Revision: revision, Reload: true}); err != nil {
			t.Fatalf("reconcile at revision %d with Dispatch refusing %s: %v", revision, refusal, err)
		}
	}
	told := func() []string {
		t.Helper()
		rows, err := pool.Query(t.Context(), `select payload->>'reason' from outbox
			where issue = $1 and kind = $2 and payload->>'kind' = 'close-refused' and payload->>'role' = 'architect' order by id`,
			issue, record.OutboxKindNotice)
		if err != nil {
			t.Fatal(err)
		}
		reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return reasons
	}

	refuse(10, "CLOSE_DELIVERY_MISSING", notJoined)
	first := told()
	if len(first) != 1 || !strings.Contains(first[0], "CLOSE_DELIVERY_MISSING: "+notJoined) {
		t.Fatalf("the architect's close-refused notices = %q, want one that gives Dispatch's code and cause", first)
	}
	refuse(10, "CLOSE_DELIVERY_MISSING", notJoined)
	refuse(11, "CLOSE_DELIVERY_MISSING", notJoined)
	if got := told(); len(got) != 1 || closes != 3 {
		t.Fatalf("after %d close requests refused for the same cause the notices are %q, want the first alone", closes, got)
	}
	refuse(12, dispatch.CloseRevisionStale, "the issue moved")
	if got := told(); len(got) != 1 {
		t.Fatalf("a stale revision told the architect %q, want no new notice", got)
	}
	refuse(13, "CLOSE_CHECK_PENDING", issue+" stays open: check c-tests has not passed.")
	if got := told(); len(got) != 2 || !strings.Contains(got[1], "CLOSE_CHECK_PENDING") {
		t.Fatalf("a refusal for another cause left the notices %q, want a second that names it", got)
	}
}

// The controller hears only an issue's creation, its close and a change of its priority, so a
// refused settled close of a tree with no architect left tells the controller nothing: the
// close-refused notice goes to the issue's own architect, as close_root's refusal does.
func TestARefusedSettledCloseOfATreeWithNoArchitectLeftGoesToItsOwnArchitect(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	const notJoined = issue + " stays open: the inputs of f1 and f2 are not joined."
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, issue, supervise.StateQueued)
	runner, publisher := refusingCloseRunner(t, pool, records, sup, issue, time.Now().UTC())
	work := &workflowRuntime{pool: pool, records: records, log: quietLogger()}
	work.outboxWake.Store(runner)
	refusal := &dispatch.Error{Status: http.StatusConflict, Code: "CLOSE_DELIVERY_MISSING", Message: notJoined}
	if err := work.tellSettledCloseRefused(t.Context(), issue, refusal); err != nil {
		t.Fatalf("tell the refusal: %v", err)
	}
	rows, err := pool.Query(t.Context(), `select issue, kind, coalesce(payload->>'kind', ''), coalesce(payload->>'role', ''),
		coalesce(payload->>'reason', '') from outbox order by id`)
	if err != nil {
		t.Fatalf("read the queued rows: %v", err)
	}
	var queued []string
	for rows.Next() {
		var to, kind, notice, role, reason string
		if err := rows.Scan(&to, &kind, &notice, &role, &reason); err != nil {
			t.Fatalf("read a queued row: %v", err)
		}
		queued = append(queued, to+" "+kind+" "+notice+" "+role)
		if to != issue || kind != string(record.OutboxKindNotice) || notice != "close-refused" || role != string(claim.RoleArchitect) ||
			!strings.Contains(reason, "CLOSE_DELIVERY_MISSING: "+notJoined) {
			t.Errorf("queued %s %s %s for %s, reason %q; want a close-refused notice for the architect of %s with Dispatch's code and cause",
				kind, notice, role, to, reason, issue)
		}
	}
	rows.Close()
	if len(queued) != 1 {
		t.Fatalf("queued %q, want the one close-refused notice for the architect of %s and none for the controller", queued, issue)
	}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	_, delivered := publisher.snapshot()
	for _, published := range delivered {
		if published.topic == controllerRoleTopic {
			t.Fatalf("published %+v on the controller's topic, want nothing for the controller", published)
		}
	}
}

func TestTheCloseReadARunnerHoldsWhenItsIssueLeavesEndsWithThatAttempt(t *testing.T) {
	t.Parallel()
	const project, issue = "LEGION", "LEGION-208"
	const path = "/api/v2/issues/" + issue
	for _, tc := range []struct {
		name   string
		status int
		code   string
	}{
		{"transport outage", http.StatusServiceUnavailable, "UNAVAILABLE"},
		{"stale close decision", http.StatusConflict, dispatch.CloseRevisionStale},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []dispatch.CloseRequest
			snapshot := dispatch.WorkflowSnapshot{
				Issue: issue, Project: project, Revision: 10, Status: "in_progress", Open: true, Labeled: true,
				Plan: &dispatch.WorkflowPlan{ID: "selected-plan", Tasks: []dispatch.WorkflowTask{{ID: "test", Role: "tester"}}},
				Tasks: []dispatch.WorkflowTaskSlot{
					{ID: "test", Key: "test", Role: "tester", Attempt: "attempt-test"},
				},
				Attempts: []dispatch.WorkflowAttempt{{
					ID: "attempt-test", Task: "test", TaskKey: "test", Current: true,
					Decision: "pass", PassStands: true, Report: &report.Receipt{ID: "test-result", Status: report.Accepted},
				}},
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.Method == http.MethodGet && req.URL.Path == path+"/workflow":
					_ = json.NewEncoder(w).Encode(snapshot)
				case req.Method == http.MethodPost && req.URL.Path == path+"/close":
					var request dispatch.CloseRequest
					if err := json.NewDecoder(req.Body).Decode(&request); err != nil {
						t.Errorf("read the close request: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					requests = append(requests, request)
					if len(requests) == 1 {
						snapshot.Status, snapshot.Revision = "backlog", 11
					}
					w.WriteHeader(tc.status)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "error": "close did not commit"})
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			st := openOutboxStore(t, isolatedOutboxPool(t))
			work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: record.NewStore(), dispatch: client,
				dispatchProject: project, log: quietLogger(), requestClose: client.RequestClose}
			queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, current dispatch.WorkflowSnapshot) error {
				return work.applyTaskSnapshot(ctx, current, client, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			reconcile := func(revision int64) error {
				return queue.reconcile(t.Context(), intake.IssueHint{Issue: issue, Revision: revision, Reload: true})
			}
			if err := reconcile(10); (err != nil) != (tc.status == http.StatusServiceUnavailable) {
				t.Fatalf("reconcile revision 10 = %v after HTTP %d", err, tc.status)
			}
			for _, revision := range []int64{11, 10} {
				if err := reconcile(revision); err != nil {
					t.Errorf("after the park, reconcile hint at revision %d: %v", revision, err)
				}
			}
			current, err := client.WorkflowSnapshot(t.Context(), issue)
			if err != nil || current.Status != "backlog" || current.Revision != 11 {
				t.Errorf("issue after close refusal and replay = %s at revision %d, %v, want backlog at 11", current.Status, current.Revision, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(requests) != 1 || requests[0].ExpectedRevision != 10 || requests[0].RequestID == "" {
				t.Errorf("close requests = %+v, want only the in-flight request at revision 10", requests)
			}
		})
	}
}

type twoMergeRetroSpecs struct {
	outboxSpecs
	head string
}

func (s twoMergeRetroSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{ReviewHead: s.head}, nil
}

func TestVerifiedTaskCloseKeepsOnlyItsLiveGeneratedWorkers(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*dispatch.WorkflowLaunch, time.Time)
		role      claim.Role
		cancelled bool
		keeps     bool
	}{
		{name: "the bound session", keeps: true},
		{name: "a bound legacy production tester", role: claim.RoleTester, keeps: true},
		{name: "an ended legacy production launch", role: claim.RoleTester, change: func(l *dispatch.WorkflowLaunch, now time.Time) { l.EndedAt = &now }},
		{name: "another session", change: func(l *dispatch.WorkflowLaunch, _ time.Time) { l.Session = "ses-other" }},
		{name: "an ended launch", change: func(l *dispatch.WorkflowLaunch, now time.Time) { l.EndedAt = &now }},
		{name: "a replaced launch", change: func(l *dispatch.WorkflowLaunch, _ time.Time) { l.Retired = true }},
		{name: "an explicitly cancelled retro", cancelled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const issue, project = custodyTestIssue, "LEGION"
			role, task := claim.RoleRetro, "generated/retro/1/default/build"
			if tc.role != "" {
				role, task = tc.role, "generated/production/1/default/build"
			}
			const revision, eventID = 10, 12
			const rightHead = "e7a6bac7c4d1c5dda7be69c9117095c5bdb70222"
			now := time.Now().UTC().Truncate(time.Microsecond)
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			root := record.Issue{Key: issue, Project: project, Tree: issue, Title: "Build",
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1,
				Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Implementing, Rank: "U", LastDispatchSeq: 1}
			putOutboxIssue(t, pool, records, root)
			st := openOutboxStore(t, pool)
			rig := newIssueRig(t)
			onTheClaimsStore(rig.sup, st, true)
			rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			rig.sup.deps.Specs = twoMergeRetroSpecs{head: rightHead}
			rig.sup.deps.RoleCommits = func(_ context.Context, _ string, role claim.Role) (bool, error) {
				return role != claim.RoleRetro && role != tc.role, nil
			}
			_, err := st.OpenTreeLifecycle(ctx, rig.project, issue, treelifecycle.AuthorityWorkflow)
			if err != nil {
				t.Fatal(err)
			}
			take, err := st.ReserveTaskTake(ctx, issue, task, revision-1)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			boot := func(agent claim.Agent, role claim.Role) (claim.Token, *supervise.Machine) {
				t.Helper()
				token, err := claim.AgentToken(rig.project, issue, agent)
				if err != nil {
					t.Fatal(err)
				}
				m, _, err := createPinnedForTest(t, rig.sup, ctx, supervise.Claim{Token: token, Project: rig.project,
					Issue: issue, Tree: issue, Role: role, State: supervise.StateQueued})
				if err != nil {
					t.Fatal(err)
				}
				rig.conns.Register(token, fake.NewConn())
				if err := m.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
					t.Fatal(err)
				}
				rig.sayReady(token, m)
				return token, m
			}
			worker, retro := boot("task-worker", role)
			otherRole := claim.RoleTester
			if role == otherRole {
				otherRole = claim.RoleImplementer
			}
			_, other := boot("task-other", otherRole)
			key := claim.TaskLaunch{Issue: issue, Task: task, Attempt: custodyTestAttempt, Launch: 1}
			launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			c := retro.Claim()
			if err := st.BindTaskProcess(ctx, launch, c.Generation); err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskSession(ctx, launch, c.Session); err != nil {
				t.Fatal(err)
			}
			if err := retro.Handle(ctx, supervise.RequestDeliver{Claim: worker, ID: launch.BindingID, Task: "Check the delivered work.",
				PlanTask: task, TaskLaunch: &key, TaskLaunchProof: launch.TaskLaunchProof}); err != nil {
				t.Fatal(err)
			}
			if err := retro.Handle(ctx, supervise.StreamTurnStart{Claim: worker, DeliveryID: launch.BindingID}); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the retro's turn to be recorded", retro.Wait)
			if got := retro.Claim(); got.State != supervise.StateWorking || got.Pending == nil || got.Pending.ID != launch.BindingID {
				t.Fatalf("before close the retro has state %s and delivery %+v, want its bound turn", got.State, got.Pending)
			}

			shown := dispatch.WorkflowLaunch{Number: 1, Session: c.Session, Agent: "task-worker"}
			if tc.change != nil {
				tc.change(&shown, now)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: project, Revision: revision, Status: "done", Labeled: true,
				Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, Role: string(role), Serves: new("default/build"),
					Attempt: custodyTestAttempt, TeamRun: take.TeamRun, LaunchReady: true, Cancelled: tc.cancelled}},
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, Task: task, TaskKey: task, Current: true,
					TeamProject: project, TeamRun: take.TeamRun, Launches: []dispatch.WorkflowLaunch{shown},
					Definition: dispatch.WorkflowTask{ID: task, BlockID: task, Role: string(role)}}},
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+issue+"/workflow":
					_ = json.NewEncoder(w).Encode(snapshot)
				case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+issue+"/events" && req.URL.Query().Get("ids") == "12":
					_ = json.NewEncoder(w).Encode(dispatchtest.Page(req.URL.Query(), []map[string]any{{"id": eventID, "seq": revision, "type": "issue.closed",
						"issue_key": issue, "project": project, "created_at": now,
						"actor": map[string]any{"kind": "session", "id": dispatch.DaemonSession(project)},
						"payload": map[string]any{"key": issue, "status": "done", "title": root.Title, "rank": root.Rank,
							"labels": []string{"legion"}, "resolved_repo": root.Repo, "closed_at": now,
							"close": map[string]string{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}}}}))
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, project, quietLogger())
			work := &workflowRuntime{pool: pool, bootStore: st, records: records, dispatch: client, dispatchProject: project, projectID: rig.project, log: quietLogger()}
			queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			queue.lifecycleHandlers = admit.Handlers(records, project, engine, admission)
			if err := queue.reconcile(ctx, intake.IssueHint{Issue: issue, Revision: revision, Event: eventID, Kind: "issue.closed"}); err != nil {
				t.Fatalf("apply the verified close: %v", err)
			}
			closed, err := store.ReadOnly(ctx, pool, "the verified close", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
				return records.Issue(ctx, tx, issue)
			})
			if err != nil || closed == nil || !closed.VerifiedClosedRoot() || !closed.ClosedOnChecksAt.Equal(now) ||
				closed.Phase != phase.Done || !closed.Lingers() {
				t.Fatalf("verified close with an unreported retro left issue %+v, error %v", closed, err)
			}

			var suspends int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'issue_suspend'`, issue).Scan(&suspends); err != nil {
				t.Fatal(err)
			}
			if (suspends == 0) != tc.keeps {
				t.Fatalf("issue suspension rows = %d, keep retro = %t", suspends, tc.keeps)
			}
			rows, err := pool.Query(ctx, `select id, payload from outbox where issue = $1
				and kind = 'supervise' and payload->>'op' = 'end_session' order by id`, issue)
			if err != nil {
				t.Fatal(err)
			}
			stops, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
				stop := record.OutboxRow{Issue: issue, Kind: record.OutboxKindSupervise}
				err := row.Scan(&stop.ID, &stop.Payload)
				return stop, err
			})
			if err != nil {
				t.Fatal(err)
			}
			runner := &outbox{project: rig.project, dispatchProject: project, pool: pool, records: records,
				trees: st, supervisor: rig.sup, log: quietLogger(), now: time.Now}
			for _, stop := range stops {
				if err := runner.execute(ctx, stop); err != nil {
					t.Fatalf("apply the close's stop row %d: %v", stop.ID, err)
				}
			}
			if got := other.Claim().State; got != supervise.StateQueued {
				t.Fatalf("the other worker is %s after close, want its session stopped", got)
			}
			got := retro.Claim()
			if tc.keeps {
				if got.State != supervise.StateWorking || got.Session != c.Session || got.Pending == nil || got.Pending.ID != launch.BindingID {
					t.Fatalf("the held retro lost its bound turn after verified close: state %s, session %s, delivery %+v", got.State, got.Session, got.Pending)
				}
				if got.ReviewLaunchHead != rightHead || got.ReviewLaunchGeneration != got.Generation {
					t.Fatalf("right retro launched at %s/%d, want %s/%d", got.ReviewLaunchHead, got.ReviewLaunchGeneration, rightHead, got.Generation)
				}
				if held, err := st.TaskProcessHeld(ctx, got); err != nil || !held {
					t.Fatalf("the original retro launch must still hold its process after verified close: %t, %v", held, err)
				}
			} else if got.State != supervise.StateQueued || !got.EndedWork.Turn {
				t.Fatalf("the stale retro still has its turn after verified close: state %s, ended work %+v", got.State, got.EndedWork)
			}
		})
	}
}
