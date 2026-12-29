package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The issue architect owns the waits and deadlines of its issue (dispatch://INFRA-3570/spec#b-w-controller).
// v-controller-list: the architect declares its wait with a deadline it picks, and the deadline reaches the
// architect of the issue that owns the wait, never the controller. The architect here holds the issue's
// @plan launch and waits for its queue entry's pull_request.finalized.
func TestAnArchitectsDeclaredDeadlineReachesOnlyThatArchitect(t *testing.T) {
	t.Parallel()
	const (
		issue     = custodyTestIssue
		attempt   = "5d0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21"
		waitID    = "0b6f1f7e-2f0c-4d55-8c1e-9d8d2f6a0c11"
		session   = "ses-issue-architect-queue-wait"
		waitingOn = "pull_request.finalized of the queue entry of LEGION-209"
	)
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue); err != nil {
		t.Fatal(err)
	}
	take, err := st.ReserveTaskTake(ctx, issue, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, attempt); err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken("legion", issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	launch, err := st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: issue, Task: "@plan", Attempt: attempt, Launch: 1}, take.TeamRun, architect)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, session); err != nil {
		t.Fatal(err)
	}
	launch.Session = session

	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	declared := deadline.Add(-2 * time.Hour)
	declaredWait := report.TaskWait{ID: waitID, Task: "@plan", Attempt: attempt, Launch: 1, Session: session,
		WaitingOn: waitingOn, WakeAt: deadline, DeclaredAt: declared, Current: true}
	var mu sync.Mutex
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 3, Open: true, Labeled: true, Status: "in_progress",
		PlanTask: &dispatch.WorkflowTaskSlot{ID: "@plan", Key: "@plan", TeamRun: take.TeamRun, Attempt: attempt},
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, Task: "@plan", TaskKey: "@plan", TeamRun: take.TeamRun, TeamProject: "LEGION",
			Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: session}}}},
		People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: waitID, Current: true, TaskWait: &declaredWait}}},
	}
	var ended []report.TaskWaitProof
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+issue+"/workflow":
			mu.Lock()
			current := snapshot
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(current)
		case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/1":
			if req.URL.Query().Get("task") != "@plan" || req.Header.Get("X-Dispatch-Task-Session") != session ||
				req.Header.Get("X-Dispatch-Task-Team") != take.TeamRun || req.Header.Get("X-Dispatch-Task-Binding") != launch.BindingID {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"eligible": true})
		case req.Method == http.MethodPut && req.URL.Path == "/api/v2/issues/"+issue+"/workflow/waits/"+waitID+"/acknowledgement":
			var body struct {
				Wait report.TaskWaitProof `json:"task_wait"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			ended = append(ended, body.Wait)
			finished := declaredWait
			at := deadline
			finished.EndedAt, finished.Current = &at, false
			snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: waitID, TaskWait: &finished}}}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"task_wait": finished})
		default:
			t.Errorf("the deadline made an unexpected Dispatch call %s %s", req.Method, req.URL.String())
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)

	work := &workflowRuntime{pool: st.Pool(), records: record.NewStore()}
	if err := work.scheduleTaskWaits(ctx, snapshot, take.TeamRun); err != nil {
		t.Fatalf("schedule the architect's declared deadline: %v", err)
	}
	var scheduled int
	var dueAt *time.Time
	if err := st.Pool().QueryRow(ctx, `select count(*), max(next_at) from outbox
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, issue, waitID).Scan(&scheduled, &dueAt); err != nil {
		t.Fatal(err)
	}
	if scheduled != 1 || dueAt == nil || !dueAt.Equal(deadline) {
		t.Fatalf("the architect's wait %s is scheduled %d times, due %v; want once, at its own deadline %s", waitID, scheduled, dueAt, deadline)
	}

	var sent []notify.Message
	now := deadline.Add(-time.Minute)
	runner := &outbox{pool: st.Pool(), records: record.NewStore(), now: func() time.Time { return now },
		project: "legion", dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), log: quietLogger(),
		reportSender: func(_ context.Context, msg notify.Message) error {
			sent = append(sent, msg)
			return nil
		}}
	row := mustOutboxRow(t, issue, record.WaitDue{ID: waitID}, deadline)
	row.ID, row.CreatedAt = 71, declared

	if err := runner.run(ctx, row); !errors.Is(err, wait.ErrWaiting) || len(sent) != 0 {
		t.Fatalf("a minute before the architect's deadline the row returned %v and sent %+v, want it to wait and send nothing", err, sent)
	}
	now = deadline
	if err := runner.run(ctx, row); err != nil {
		t.Fatalf("deliver the architect's deadline: %v", err)
	}
	want := "The time of your wait " + waitID + " came.\nYou waited on this: " + waitingOn +
		"\nContinue the work as it stands. If you must wait more, declare a new wait."
	if len(sent) != 1 {
		t.Fatalf("the architect's deadline sent %d messages %+v, want one", len(sent), sent)
	}
	if sent[0].Target != session {
		t.Fatalf("the architect's deadline went to %q, want the architect's own @plan session %q and not the controller %q",
			sent[0].Target, session, claim.ControllerToken("legion"))
	}
	if sent[0].Text != want || sent[0].SourceSession != dispatch.DaemonSession("LEGION") || !sent[0].LiveOnly ||
		sent[0].IdempotencyKey != record.OutboxPublishKey(row.ID, row.CreatedAt) {
		t.Fatalf("the architect's deadline message is %+v, want the text %q from the daemon, live only, keyed by its row", sent[0], want)
	}
	mu.Lock()
	proofs := append([]report.TaskWaitProof(nil), ended...)
	mu.Unlock()
	wantProof := report.TaskWaitProof{Task: "@plan", Attempt: attempt, Launch: 1, Session: session, TeamRun: take.TeamRun, BindingID: launch.BindingID}
	if len(proofs) != 1 || proofs[0] != wantProof {
		t.Fatalf("Dispatch ended the wait with %+v, want once with the architect's launch proof %+v", proofs, wantProof)
	}

	if err := runner.run(ctx, row); err != nil || len(sent) != 1 {
		t.Fatalf("replaying the delivered deadline returned %v and sent %d messages, want no second message", err, len(sent))
	}
	t.Logf("wait %s of %s's architect on %s was due %s and reached session %s once", waitID, issue, waitingOn, deadline.Format(time.RFC3339Nano), session)
}
