package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTaskTakeReplaysTheSavedDependencyEvidenceAfterLosingItsReply(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	const dependencies = `[{"issue":"LEGION-210","evidence":"0f938921-1b8c-4973-9da3-27469dc5c8a0"},
		{"issue":"OTHER-17","task_key":"OTHER-17/plan-md#build@1","attempt":"999b672b-3410-4054-890a-91b3d7e22bac",
		 "repository":"acme/widgets","revision":"afc27ea4919b09d87d4eded8c9fd40ff2636f666","evidence":"805abf9b-883d-4947-9997-e977c71b72e6"}]`
	const updated = `[{"issue":"LEGION-210","evidence":"48173642-dec7-4ac6-8fa8-5772a5cec25e"}]`
	type takeWire struct {
		TeamRun           string              `json:"team_run"`
		RequestID         string              `json:"request_id"`
		ReadinessRevision int64               `json:"readiness_revision"`
		DependencyInputs  []map[string]string `json:"dependency_inputs"`
	}
	var wantInputs []map[string]string
	if err := json.Unmarshal([]byte(dependencies), &wantInputs); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var takes []takeWire
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/LEGION-209/workflow":
			if len(takes) == 0 {
				fmt.Fprintf(w, `{"issue":"LEGION-209","project":"LEGION","revision":7,"open":true,
					"tasks":[{"key":"build","ready":true,"readiness_revision":7,"dependency_inputs":%s}]}`, dependencies)
				return
			}
			fmt.Fprintf(w, `{"issue":"LEGION-209","project":"LEGION","revision":8,"open":true,
				"tasks":[{"key":"build","team_run":%q,"attempt":%q,"launch_ready":true,"readiness_revision":8,"dependency_inputs":%s}]}`,
				takes[0].TeamRun, custodyTestAttempt, updated)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v2/issues/LEGION-209/tasks/build/take":
			var take takeWire
			if err := json.NewDecoder(r.Body).Decode(&take); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			takes = append(takes, take)
			if take.RequestID == "" || take.TeamRun == "" || take.ReadinessRevision != 7 ||
				!reflect.DeepEqual(take.DependencyInputs, wantInputs) || !reflect.DeepEqual(take, takes[0]) {
				w.WriteHeader(http.StatusConflict)
				return
			}
			_ = json.NewEncoder(w).Encode(dispatch.TaskGrant{Task: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	readClient := dispatch.New(server.URL, 1, server.Client().Transport)
	snapshot, err := readClient.WorkflowSnapshot(ctx, custodyTestIssue)
	if err != nil || len(snapshot.Tasks) != 1 {
		t.Fatalf("read the initial dependency snapshot: %+v, %v", snapshot.Tasks, err)
	}
	lost := &lostTakeResponse{RoundTripper: server.Client().Transport}
	w := &workflowRuntime{bootStore: st, dispatch: dispatch.New(server.URL, 1, lost), dispatchProject: "LEGION", projectID: "legion"}
	firstErr := w.launchSelectedTask(ctx, snapshot, snapshot.Tasks[0])
	mu.Lock()
	firstTakes := append([]takeWire{}, takes...)
	mu.Unlock()
	if len(firstTakes) != 1 || !reflect.DeepEqual(firstTakes[0].DependencyInputs, wantInputs) {
		t.Fatalf("the first take sent %+v, want the exact verified dependency evidence %v", firstTakes, wantInputs)
	}
	if !lost.lost || firstErr == nil {
		t.Fatalf("the committed take's successful reply was not lost: %v", firstErr)
	}
	reopened, err := store.Open(ctx, st.Pool().Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reopened.Close)
	pending, found, err := reopened.PendingTaskTake(ctx, custodyTestIssue, "build")
	if err != nil || !found || pending.RequestID != firstTakes[0].RequestID || pending.ReadinessRevision != 7 || pending.TakeBasis == "" {
		t.Fatalf("take after restarting = %+v, %t, %v, want the first request at revision 7 with its dependency evidence", pending, found, err)
	}
	fresh, err := readClient.WorkflowSnapshot(ctx, custodyTestIssue)
	if err != nil || len(fresh.Tasks) != 1 || fresh.Tasks[0].ReadinessRevision != 8 {
		t.Fatalf("read the changed dependency snapshot: %+v, %v", fresh.Tasks, err)
	}
	restarted := &workflowRuntime{bootStore: reopened, dispatch: readClient, dispatchProject: "LEGION", projectID: "legion"}
	if err := restarted.launchSelectedTask(ctx, fresh, fresh.Tasks[0]); err != nil {
		t.Fatal(err)
	}
	// An answered take is reused only for its exact readiness revision and input basis.
	saved, err := reopened.ReserveTaskTakeWithBasis(ctx, custodyTestIssue, "build", 7, pending.TakeBasis)
	if err != nil || saved.Attempt != custodyTestAttempt || saved.RequestID != pending.RequestID || saved.TakeBasis != pending.TakeBasis {
		t.Fatalf("replayed take = %+v, %v, want the original grant for request %s", saved, err, pending.RequestID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(takes) != 2 || !reflect.DeepEqual(takes[0], takes[1]) {
		t.Fatalf("Dispatch received %+v, want identical takes across the restart", takes)
	}
}

type changedTaskTakeDispatch struct {
	*pacedLaunchDispatch
	takes       []dispatch.TaskTake
	granted     dispatch.TaskTake
	grantFirst  bool
	refuseFresh bool
}

var errNoTaskTakeAnswer = &dispatch.TransientError{Err: errors.New("the take received no answer")}

func (d *changedTaskTakeDispatch) TakeTask(_ context.Context, issue, key string, take dispatch.TaskTake) (dispatch.TaskGrant, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.takes = append(d.takes, take)
	first := len(d.takes) == 1
	if first && !d.grantFirst {
		return dispatch.TaskGrant{}, errNoTaskTakeAnswer
	}
	slot := &d.snapshot.Tasks[0]
	if issue != d.snapshot.Issue || key != slot.Key {
		return dispatch.TaskGrant{}, unknownLaunch
	}
	if slot.Attempt != "" && reflect.DeepEqual(take, d.granted) {
		return dispatch.TaskGrant{Task: key, TeamRun: take.TeamRun, Attempt: slot.Attempt}, nil
	}
	if !slot.Ready || take.ReadinessRevision != slot.ReadinessRevision || (!first && d.refuseFresh) {
		return dispatch.TaskGrant{}, staleLaunch
	}
	task := dispatch.WorkflowTask{ID: slot.ID, Role: slot.Role, Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	slot.Ready, slot.LaunchReady, slot.Attempt, slot.TeamRun = false, true, custodyTestAttempt, take.TeamRun
	d.snapshot.Attempts = append(d.snapshot.Attempts, dispatch.WorkflowAttempt{
		ID: slot.Attempt, TaskKey: key, TeamRun: take.TeamRun, TeamIssue: issue, TeamProject: "LEGION", Current: true, Definition: task,
		PreparedPlacement: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: pacedLaunchRepo,
			PullRequest: pacedLaunchPull, Revision: pacedLaunchHead},
	})
	d.granted = take
	if first {
		return dispatch.TaskGrant{}, errNoTaskTakeAnswer
	}
	return dispatch.TaskGrant{Task: key, TeamRun: take.TeamRun, Attempt: slot.Attempt}, nil
}

func TestTheLastReadinessEventStartsATaskAfterItsOldTakeIsRefused(t *testing.T) {
	t.Parallel()
	testTaskTakeAfterReadinessChange(t, false, false)
}

func TestTheLastReadinessEventRecoversTheGrantWhoseAnswerWasLost(t *testing.T) {
	t.Parallel()
	testTaskTakeAfterReadinessChange(t, true, false)
}

func TestTheLastReadinessEventSettlesARefusalOfTheNewTake(t *testing.T) {
	t.Parallel()
	testTaskTakeAfterReadinessChange(t, false, true)
}

func testTaskTakeAfterReadinessChange(t *testing.T, grantFirst, refuseFresh bool) {
	t.Helper()
	const task = "joined-check"
	const older, current = 6, 7
	st := taskCustodyTestStore(t)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, "update issues set last_dispatch_seq = $2 where key = $1", custodyTestIssue, current); err != nil {
		t.Fatal(err)
	}
	snapshot := &dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress",
		Labeled: true, Revision: older, Tasks: []dispatch.WorkflowTaskSlot{{
			ID: task, Key: task, Role: "tester", Ready: true, ReadinessRevision: older,
		}}}
	r := runPacedLaunchRig(t, st, snapshot, task, func(ctx context.Context, r *pacedLaunchRig, read dispatch.WorkflowSnapshot) error {
		return r.w.launchSelectedTask(ctx, read, read.Tasks[0])
	})
	board := &changedTaskTakeDispatch{pacedLaunchDispatch: r.dispatch, grantFirst: grantFirst, refuseFresh: refuseFresh}
	r.w.dispatch, r.w.life = board, ctx
	first := make(chan error, 1)
	if !r.w.taskIssues.offer(ctx, intake.IssueHint{Issue: custodyTestIssue, Revision: older, Reload: true}, func(err error) { first <- err }) {
		t.Fatal("the queue refused the first read")
	}
	testwait.Receive(t, "the first read to attempt the take", r.applied)
	if err := testwait.Receive(t, "the first take to finish without an answer", first); !errors.Is(err, errNoTaskTakeAnswer) {
		t.Fatalf("the first take returned %v, want no answer", err)
	}
	old, pending, err := st.PendingTaskTake(ctx, custodyTestIssue, task)
	if err != nil || !pending || old.ReadinessRevision != older {
		t.Fatalf("the first read left take %+v (pending %t, error %v), want a pending take at readiness %d", old, pending, err, older)
	}
	board.change(func() {
		snapshot.Revision, snapshot.Tasks[0].ReadinessRevision = current, current
		grantTeamPlan(snapshot, old.TeamRun)
	})
	settled := make(chan error, 1)
	hint := intake.IssueHint{Issue: custodyTestIssue, Revision: current, Event: current, Kind: report.TaskChangedEvent, Reload: true}
	if !r.w.taskIssues.offer(ctx, hint, func(err error) { settled <- err }) {
		t.Fatal("the queue refused the readiness event")
	}
	testwait.Receive(t, "the readiness event to replay the pending take", r.applied)
	if err := testwait.Receive(t, "the last readiness event to settle", settled); err != nil {
		t.Fatal(err)
	}
	board.mu.Lock()
	takes := slices.Clone(board.takes)
	board.mu.Unlock()
	if len(takes) < 2 || takes[0].RequestID != old.RequestID || !reflect.DeepEqual(takes[1], takes[0]) {
		t.Fatalf("the last event left %d starts and takes %+v, want an exact replay of the unanswered request",
			len(r.rt.CallsOf("Spawn")), takes)
	}
	if grantFirst {
		if len(takes) != 2 {
			t.Fatalf("the exact grant replay took the task again: %+v", takes)
		}
	} else if len(takes) != 3 || takes[2].RequestID == old.RequestID || takes[2].ReadinessRevision != current {
		t.Fatalf("the last event left %d starts and takes %+v, want exactly one new request at readiness %d",
			len(r.rt.CallsOf("Spawn")), takes, current)
	}
	if refuseFresh {
		if pending, found, err := st.PendingTaskTake(ctx, custodyTestIssue, task); err != nil || found {
			t.Fatalf("the refusal left an unanswered take %+v (found %t, error %v)", pending, found, err)
		}
		if spawns := len(r.rt.CallsOf("Spawn")); spawns != 0 || r.w.taskIssues.owesRetry() {
			t.Fatalf("the refusal left %d starts and owes a paced read: %t", spawns, r.w.taskIssues.owesRetry())
		}
		return
	}
	testwait.Receive(t, "the saved grant's read to start the tester", r.applied)
	r.started(pacedLaunchHead)
	var grants int
	if err := st.Pool().QueryRow(ctx, `select count(*) from task_take_requests
		where issue = $1 and task_key = $2 and attempt is not null and not refused`, custodyTestIssue, task).Scan(&grants); err != nil || grants != 1 {
		t.Fatalf("recorded grants = %d (%v), want one", grants, err)
	}
}
