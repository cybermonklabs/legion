package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskIssueQueueOrdersAWhileTheSameReceiverRunsB(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		bypassA2 bool
	}{
		{name: "issue key orders A"},
		{name: "the observer catches a second A that bypasses the issue key", bypassA2: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			assertTaskIssueQueueOrder(t, row.bypassA2)
		})
	}
}

func assertTaskIssueQueueOrder(t *testing.T, bypassA2 bool) {
	t.Helper()
	r := newBusRig(t)
	a, b := r.key(1), r.key(2)
	a1, a2, b1 := r.issueUpdated(a, "in_progress", 2), r.issueUpdated(a, "in_progress", 3), r.issueUpdated(b, "in_progress", 2)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		for _, issue := range []string{a, b} {
			if cutoverSnapshot(req, issue) {
				writeCutoverSnapshot(t, w, r.cfg.Project, issue, 3)
				return true
			}
		}
		return false
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	aEntered := make(chan struct{})
	releaseA := make(chan struct{})
	a2Ran := make(chan bool, 1)
	bRan := make(chan struct{}, 1)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if snapshot.Issue != hint.Issue || snapshot.Revision != 3 {
			return fmt.Errorf("read workflow %+v for hint %+v", snapshot, hint)
		}
		switch hint.Event {
		case a1.ID:
			close(aEntered)
			select {
			case <-releaseA:
			case <-ctx.Done():
				return ctx.Err()
			}
		case a2.ID:
			select {
			case <-releaseA:
				a2Ran <- false
			default:
				a2Ran <- true
			}
		case b1.ID:
			bRan <- struct{}{}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, func(ctx context.Context, hint intake.IssueHint, done func(error)) bool {
		if bypassA2 && hint.Event == a2.ID {
			go func() { done(queue.reconcile(ctx, hint)) }()
			return true
		}
		return queue.offer(ctx, hint, done)
	})
	defer consumers.Close()
	r.publish(a1)
	testwait.ReceiveWithin(t, taskCutoverObservation, "A1's in-flight snapshot", "hold A until the probe exercises A2 and B", aEntered)
	r.publish(a2)
	through := r.publish(b1)
	testwait.ReceiveWithin(t, taskCutoverObservation, "B's applied snapshot", "B uses the same receiver while A1 remains held", bRan)
	if bypassA2 {
		if early := testwait.ReceiveWithin(t, taskCutoverObservation, "A2's deliberately unordered run", "the detector must report that A1 is still held", a2Ran); !early {
			t.Fatal("the planted order fault did not reach the detector")
		}
	} else {
		select {
		case <-a2Ran:
			t.Fatal("A2 ran before A1 released its issue key")
		default:
		}
	}
	close(releaseA)
	if !bypassA2 {
		if early := testwait.ReceiveWithin(t, taskCutoverObservation, "A2's ordered run", "A2 must resume after A1", a2Ran); early {
			t.Fatal("A2 observed A1 still in its issue worker")
		}
	}
	r.handled(through)
}

func TestTaskIssueQueueReadsAnArrivalDuringTheInitialRoster(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue := r.key(1)
	arrival := r.issueUpdated(issue, "in_progress", 6)
	listed := make(chan struct{})
	releaseList := make(chan struct{})
	seen := make(chan intake.IssueHint, 1)
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues":
			close(listed)
			select {
			case <-releaseList:
			case <-req.Context().Done():
				return true
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte("[]"))
			return true
		case outsideTaskRosterRequest(req, r.cfg.Project):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"grants":[]}`))
			return true
		case cutoverSnapshot(req, issue):
			writeCutoverSnapshot(t, w, r.cfg.Project, issue, 6)
			return true
		}
		return false
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	w := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if snapshot.Issue != issue || snapshot.Revision != 6 {
			return fmt.Errorf("the arrival read a different snapshot: %+v", snapshot)
		}
		seen <- hint
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()
	rosterDone := make(chan error, 1)
	go func() { rosterDone <- queue.readRoster(ctx) }()
	testwait.ReceiveWithin(t, taskCutoverObservation, "the initial roster cut", "hold the listing empty until JetStream delivers the new issue", listed)
	through := r.publish(arrival)
	delivered := testwait.ReceiveWithin(t, taskCutoverObservation, "issue revision 6 during the initial listing", "the listing did not contain this issue", seen)
	if delivered.Event != arrival.ID || delivered.Revision != 6 {
		t.Fatalf("the worker reconciled %+v, want the exact arrival %+v", delivered, arrival)
	}
	close(releaseList)
	if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the initial roster return", "the list must finish after the new issue was read", rosterDone); err != nil {
		t.Fatal(err)
	}
	r.handled(through)
}

const outsideQueuePlanAttempt = "c04b9381-9d94-4d97-abac-9c0a0309e536"

func TestTaskIssueQueueRoutesOutsideGrantByExecutingTeam(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		project     string
		grant       bool
		wantApplied bool
	}{
		{name: "executing project", project: "local", grant: true, wantApplied: true},
		{name: "different project", project: "OTHER", grant: true},
		{name: "no grant"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newBusRig(t)
			team, run := seedOutsideTaskQueueTeam(t, r)
			project := row.project
			if project == "local" {
				project = r.cfg.Project
			}
			queue, applied := outsideTaskQueueFixture(t, r, team, run, project, row.grant)
			done := make(chan error, 1)
			if !queue.offer(t.Context(), intake.IssueHint{Issue: "SOURCE-102", Revision: 8, Reload: true}, func(err error) { done <- err }) {
				t.Fatal("the issue worker refused the controlled notification")
			}
			if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the outside issue worker", row.name, done); err != nil {
				t.Fatalf("settle the outside source notification: %v", err)
			}
			select {
			case snapshot := <-applied:
				if !row.wantApplied {
					t.Fatalf("an unheld source reached apply: %+v", snapshot)
				}
				assertOutsideTaskQueueSnapshot(t, snapshot, run)
			default:
				if row.wantApplied {
					t.Fatal("the locally held ready grant never reached apply")
				}
			}
			assertOutsideTaskQueueAdmission(t, r, team)
		})
	}
}

func TestTaskIssueQueueRestoresOnlyOutsideGrants(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	team, run := seedOutsideTaskQueueTeam(t, r)
	queue, applied := outsideTaskQueueFixture(t, r, team, run, r.cfg.Project, true)
	for _, reason := range []string{"boot", "resubscribe"} {
		if err := queue.readRoster(t.Context()); err != nil {
			t.Fatalf("%s roster: %v", reason, err)
		}
		snapshot := testwait.ReceiveWithin(t, taskCutoverObservation, reason+" outside grant", "the active source does not appear in the local issue list", applied)
		assertOutsideTaskQueueSnapshot(t, snapshot, run)
	}
	assertOutsideTaskQueueAdmission(t, r, team)
}

func seedOutsideTaskQueueTeam(t *testing.T, r *busRig) (team, run string) {
	t.Helper()
	ctx := t.Context()
	team = r.key(1)
	if _, err := r.st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, $1, 'Executing team', 'implementing', 1, 'in_progress', 'A', 1)`, team, r.cfg.Project); err != nil {
		t.Fatal(err)
	}
	if _, err := r.st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, team); err != nil {
		t.Fatal(err)
	}
	take, err := r.st.ReserveTaskTake(ctx, team, "@plan", 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(ctx, take, outsideQueuePlanAttempt); err != nil {
		t.Fatal(err)
	}
	return team, take.TeamRun
}

func outsideTaskQueueFixture(t *testing.T, r *busRig, team, run, project string, held bool, extra ...func(http.ResponseWriter, *http.Request) bool) (*taskIssueQueue, <-chan dispatch.WorkflowSnapshot) {
	t.Helper()
	const source = "SOURCE-102"
	const attempt = "6977ccca-4b0c-4ab2-9aca-4cbd47791156"
	grants := []map[string]any{}
	tasks := []map[string]any{{"id": "other", "key": "other", "ready": true, "readiness_revision": 7}}
	definitions := []map[string]any{
		{"id": "other", "role": "implementer", "needs": []string{}},
		{"id": "needed", "role": "implementer", "needs": []string{}},
	}
	attempts := []map[string]any{}
	if held {
		if project == r.cfg.Project {
			grants = append(grants, map[string]any{"issue": source, "revision": 8, "task": "needed", "attempt": attempt, "team_run": run, "team_issue": team})
		}
		tasks = append(tasks, map[string]any{"id": "needed", "key": "needed", "ready": false, "attempt": attempt, "team_run": run, "readiness_revision": 8})
		attempts = append(attempts, map[string]any{
			"id": attempt, "task": "needed", "task_key": "needed", "current": true, "team_run": run, "team_project": project, "team_issue": team,
			"definition": definitions[1], "inputs": []any{}, "launches": []any{},
		})
	}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		for _, serve := range extra {
			if serve(w, req) {
				return true
			}
		}
		var body any
		switch {
		case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues":
			if req.URL.Query().Get("project") != r.cfg.Project {
				t.Errorf("issue listing was not scoped to %s: %s", r.cfg.Project, req.URL)
			}
			body = []any{}
		case outsideTaskRosterRequest(req, r.cfg.Project):
			body = map[string]any{"grants": grants}
		case cutoverSnapshot(req, source):
			body = map[string]any{
				"issue": source, "project": "SOURCE", "revision": 8, "repository": liveRepo, "open": true,
				"plan":   map[string]any{"id": "selected", "generation": 1, "source": "plan", "tasks": definitions},
				"people": map[string]any{"status": map[string]any{"value": "backlog", "issue_revision": 8}},
				"tasks":  tasks, "attempts": attempts, "checks": []any{}, "failure_rounds": []any{},
				"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
			}
		case cutoverSnapshot(req, team):
			body = map[string]any{
				"issue": team, "project": r.cfg.Project, "revision": 1, "repository": liveRepo, "open": true,
				"plan_task": map[string]any{"id": "@plan", "key": "@plan", "attempt": outsideQueuePlanAttempt, "team_run": run, "readiness_revision": 1},
				"people":    map[string]any{"status": map[string]any{"value": "in_progress", "issue_revision": 1}},
				"tasks":     []any{}, "attempts": []map[string]any{
					{"id": outsideQueuePlanAttempt, "task": "@plan", "task_key": "@plan", "team_run": run, "team_project": r.cfg.Project, "team_issue": team, "current": true},
				},
			}
		default:
			t.Errorf("unexpected Dispatch request: %s %s", req.Method, req.URL)
			w.WriteHeader(http.StatusNotFound)
			return true
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("write Dispatch fixture: %v", err)
		}
		return true
	})
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	applied := make(chan dispatch.WorkflowSnapshot, 4)
	w := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, dispatch: client, dispatchProject: r.cfg.Project,
		projectID: r.project, log: quietLogger(), now: time.Now, life: t.Context()}
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		select {
		case applied <- snapshot:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return queue, applied
}

func assertOutsideTaskQueueSnapshot(t *testing.T, snapshot dispatch.WorkflowSnapshot, run string) {
	t.Helper()
	if snapshot.Issue != "SOURCE-102" || snapshot.Project != "SOURCE" || snapshot.People == nil || snapshot.People.Status.Value != "backlog" {
		t.Fatalf("source changed attribution or status: %+v", snapshot)
	}
	if len(snapshot.Tasks) != 1 || snapshot.Tasks[0].Key != "needed" || snapshot.Tasks[0].Ready ||
		len(snapshot.Attempts) != 1 || snapshot.Attempts[0].ID != "6977ccca-4b0c-4ab2-9aca-4cbd47791156" ||
		!snapshot.Attempts[0].Current || snapshot.Attempts[0].TeamRun != run {
		t.Fatalf("apply did not receive exactly the ready held task and its original attempt: %+v", snapshot)
	}
}

func assertOutsideTaskQueueAdmission(t *testing.T, r *busRig, team string) {
	t.Helper()
	var slots, sourceIssues, sourceClaims int
	err := r.st.Pool().QueryRow(t.Context(), `select (select count(*) from slots where issue = $1),
		(select count(*) from issues where key like 'SOURCE-%'), (select count(*) from claims where issue like 'SOURCE-%')`, team).
		Scan(&slots, &sourceIssues, &sourceClaims)
	if err != nil {
		t.Fatal(err)
	}
	if slots != 1 || sourceIssues != 0 || sourceClaims != 0 {
		t.Fatalf("executing team slots=%d, source admission records=%d, source claims=%d", slots, sourceIssues, sourceClaims)
	}
}

func outsideTaskRosterRequest(req *http.Request, project string) bool {
	return req.Method == http.MethodGet && req.URL.Path == "/api/v2/projects/"+project+"/outside-task-grants"
}

func startTaskQueueReceiver(t *testing.T, ctx context.Context, r *busRig, client *dispatch.HTTPClient, handoff func(context.Context, intake.IssueHint, func(error)) bool, configure ...func(*intake.ConsumerSpec)) *intake.Consumers {
	t.Helper()
	spec := intake.ConsumerSpec{
		Project: r.cfg.Project, Names: r.cfg.ConsumerNames, AckWait: time.Minute, Logger: quietLogger(),
		ReadDispatchEvent: client.IssueEvent, ReadDispatchProjectEvent: client.ProjectEvent, HandoffIssue: handoff,
	}
	for _, apply := range configure {
		apply(&spec)
	}
	consumers, err := intake.OpenConsumers(ctx, r.js, r.st.Pool(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if err := consumers.StartDispatch(ctx); err != nil {
		consumers.Close()
		t.Fatal(err)
	}
	return consumers
}
