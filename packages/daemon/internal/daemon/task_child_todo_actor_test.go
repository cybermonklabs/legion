package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	childTodoProject  = "LEGION"
	childTodoParent   = "LEGION-41"
	childTodoChild    = "LEGION-42"
	childTodoAttempt  = "0b7d4f8e-2f6a-4c1e-9d3b-5a8c7e6f1d20"
	childTodoCloseID  = 30
	childTodoCloseSeq = 11
	childTodoMoveID   = 31
	childTodoMoveSeq  = 12
)

type childTodoEvent struct {
	ID        int64          `json:"id"`
	IssueKey  string         `json:"issue_key"`
	Project   string         `json:"project"`
	Seq       int64          `json:"seq"`
	Type      string         `json:"type"`
	Notify    bool           `json:"notify"`
	CreatedAt time.Time      `json:"created_at"`
	Actor     any            `json:"actor"`
	Payload   map[string]any `json:"payload"`
}

type childTodoOutcome struct {
	StoppedBy  string
	Phase      phase.Phase
	Generation uint64
	Slotted    bool
	KeepsTeam  bool
	Decided    []taskgraph.Action
}

// TestATaskFormChildsNextChangeWithNoActorLeavesItsParentAsAPersonsDoes moves a delivered task-form child to todo,
// once as a person and once in an event that names no actor. The daemon applies the person's move, and after
// either move the parent keeps its unrelated task running and its task that needs the delegated child waiting.
func TestATaskFormChildsNextChangeWithNoActorLeavesItsParentAsAPersonsDoes(t *testing.T) {
	t.Parallel()
	person := childTodoParentOutcome(t, "a person", map[string]string{"kind": "user", "id": "a-person"},
		dispatch.Actor{Kind: "user", ID: "a-person"}, true)
	absent := childTodoParentOutcome(t, "no actor", nil, dispatch.Actor{}, false)
	if !reflect.DeepEqual(absent, person) {
		t.Fatalf("the parent after the child's todo with no actor = %+v, want the outcome of the person's todo, %+v", absent, person)
	}
}

func childTodoParentOutcome(t *testing.T, label string, actor any, source dispatch.Actor, handled bool) childTodoOutcome {
	t.Helper()
	ctx := t.Context()
	at := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	closedAt, movedAt := at, at.Add(time.Minute)
	parentKey := childTodoParent
	st := openOutboxStore(t, isolatedOutboxPool(t))
	records := record.NewStore()
	putOutboxIssue(t, st.Pool(), records, record.Issue{Key: childTodoParent, Tree: childTodoParent, Project: childTodoProject,
		Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		HandedOver: true, LastDispatchSeq: 5, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	putOutboxIssue(t, st.Pool(), records, record.Issue{Key: childTodoChild, Tree: childTodoParent, Parent: &parentKey,
		Project: childTodoProject, Title: "Child", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done",
		HandedOver: true, LastDispatchSeq: childTodoCloseSeq, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	if _, err := st.Pool().Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, childTodoParent); err != nil {
		t.Fatal(err)
	}
	token, err := claim.ProjectToken(childTodoProject)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.OpenTreeLifecycle(ctx, token, childTodoParent, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	team, err := st.EnsureAdmittedTaskTeamRun(ctx, childTodoProject, childTodoParent)
	if err != nil || team == "" {
		t.Fatalf("the admitted parent %s has team %q: %v", childTodoParent, team, err)
	}

	issuePayload := func(status string, changed []string, closed *time.Time) map[string]any {
		return map[string]any{"key": childTodoChild, "project": childTodoProject, "title": "Child", "rank": "B", "status": status,
			"parent": childTodoParent, "labels": []string{"legion"}, "changed": changed, "closed_at": closed, "blocked_by": []string{},
			"resolved_repo": "acme/widgets", "external_links": []any{}, "claim": nil, "priority": nil, "resolved_priority": nil,
			"priority_from": nil, "created_at": at.Add(-time.Hour)}
	}
	closed := issuePayload("done", []string{"status", "closed_at"}, &closedAt)
	closed["close"] = map[string]string{"disposition": "verified", "request_id": "5d2f0a3e-8c41-4b7a-9e6d-1f3c2b4a5e60"}
	events := []childTodoEvent{
		{ID: childTodoCloseID, IssueKey: childTodoChild, Project: childTodoProject, Seq: childTodoCloseSeq, Type: "issue.closed",
			Notify: true, CreatedAt: closedAt, Actor: map[string]string{"kind": "session", "id": dispatch.DaemonSession(childTodoChild)},
			Payload: closed},
		{ID: childTodoMoveID, IssueKey: childTodoChild, Project: childTodoProject, Seq: childTodoMoveSeq, Type: "issue.updated",
			Notify: true, CreatedAt: movedAt, Actor: actor, Payload: issuePayload("todo", []string{"status", "closed_at"}, nil)},
	}
	delegated := dispatch.WorkflowTask{ID: "delegated", Role: "implementer", Needs: []string{}, ChildIssue: childTodoChild, Merges: new(false)}
	unrelated := dispatch.WorkflowTask{ID: "unrelated", Role: "implementer", Needs: []string{}}
	waiting := dispatch.WorkflowTask{ID: "waiting", Role: "tester", Needs: []string{"delegated"}}
	childState := dispatch.WorkflowIssueState{Issue: childTodoChild, Status: "todo", Open: true}
	snapshots := map[string]dispatch.WorkflowSnapshot{
		childTodoParent: {Issue: childTodoParent, Project: childTodoProject, Revision: 7, Open: true, Status: "in_progress", Labeled: true,
			Admission: dispatch.WorkflowAdmission{Eligible: true},
			Children:  []dispatch.WorkflowChild{{WorkflowIssueState: childState, TaskKey: "delegated", Labeled: true}},
			Plan: &dispatch.WorkflowPlan{ID: "plan-of-" + childTodoParent, Generation: 1, Source: "owner", Group: "owner",
				Tasks: []dispatch.WorkflowTask{unrelated, delegated, waiting}},
			Tasks: []dispatch.WorkflowTaskSlot{
				{ID: "unrelated", Key: "unrelated", Role: "implementer", ReadinessRevision: 6, Attempt: childTodoAttempt, TeamRun: team, LaunchReady: true},
				{ID: "delegated", Key: "delegated", Role: "implementer", ReadinessRevision: 6, Child: &childState},
				{ID: "waiting", Key: "waiting", Role: "tester", ReadinessRevision: 6},
			}},
		childTodoChild: {Issue: childTodoChild, Project: childTodoProject, Revision: childTodoMoveSeq, Open: true, Status: "todo", Labeled: true,
			Parent: &dispatch.WorkflowTaskReference{Issue: childTodoParent, TaskKey: "delegated"},
			Plan: &dispatch.WorkflowPlan{ID: "plan-of-" + childTodoChild, Generation: 1, Source: "owner", Group: "owner",
				Tasks: []dispatch.WorkflowTask{{ID: "work", Role: "implementer", Needs: []string{}}}},
			Tasks: []dispatch.WorkflowTaskSlot{{ID: "work", Key: "work", Role: "implementer", ReadinessRevision: childTodoMoveSeq}},
			People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "todo", IssueRevision: childTodoMoveSeq,
				Changed: &dispatch.WorkflowPeopleSource{EventID: childTodoMoveID, Sequence: childTodoMoveSeq, At: movedAt, Actor: source}}}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodGet {
			if key, ok := strings.CutPrefix(req.URL.Path, "/api/v2/issues/"); ok {
				if key, ok = strings.CutSuffix(key, "/workflow"); ok {
					if snapshot, found := snapshots[key]; found {
						_ = json.NewEncoder(w).Encode(snapshot)
						return
					}
				}
			}
			if key, ok := strings.CutPrefix(req.URL.Path, "/api/v1/issues/"); ok {
				if key, ok = strings.CutSuffix(key, "/events"); ok {
					page := []childTodoEvent{}
					ids, after := req.URL.Query().Get("ids"), req.URL.Query().Get("after")
					for _, event := range events {
						if event.IssueKey != key {
							continue
						}
						if ids != "" && strconv.FormatInt(event.ID, 10) == ids {
							page = append(page, event)
						}
						if seq, err := strconv.ParseInt(after, 10, 64); ids == "" && err == nil && event.Seq > seq {
							page = append(page, event)
						}
					}
					_ = json.NewEncoder(w).Encode(page)
					return
				}
			}
		}
		t.Errorf("%s: unexpected Dispatch request %s %s", label, req.Method, req.URL)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	engine := workflow.New(records, workflow.Config{Project: childTodoProject, Repositories: testRepositories, Linger: time.Hour},
		quietLogger(), workflowtest.Core)
	engine.UseTaskSynchronize()
	admission := admit.New(records, engine, 2, childTodoProject, quietLogger())
	admission.UseTaskAdmission(client.WorkflowSnapshot, func(string) {})
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, dispatch: client, dispatchProject: childTodoProject,
		engine: engine, admission: admission, log: quietLogger(), now: time.Now}
	var decided []taskgraph.Action
	var applied bool
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		if snapshot.Issue != childTodoParent {
			return nil
		}
		held, err := st.TaskTeamRun(ctx, snapshot.Issue)
		if err != nil {
			return err
		}
		local, err := work.readLocalTaskIssueFacts(ctx, snapshot.Issue)
		if err != nil {
			return err
		}
		facts, _, _ := taskGraphInputs(snapshot, local, held, time.Now())
		decided, applied = taskgraph.Decide(facts), true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(records, childTodoProject, engine, admission)

	move := intake.IssueHint{Issue: childTodoChild, Revision: childTodoMoveSeq, Event: childTodoMoveID, Kind: "issue.updated", Lifecycle: true}
	if err := queue.reconcile(ctx, move); err != nil {
		t.Fatalf("%s: the daemon could not settle the todo of %s: %v", label, childTodoChild, err)
	}
	child := childTodoRecord(t, st.Pool(), records, childTodoChild)
	t.Logf("%s: the daemon's record of %s after its todo: phase %s, generation %d, status %s, Dispatch status %s, revision %d, next change %d",
		label, childTodoChild, child.Phase, child.Generation, child.Status, child.DispatchStatus, child.LastDispatchSeq, child.NextChange)
	if handled && (child.LastDispatchSeq != childTodoMoveSeq || child.DispatchStatus != "todo") {
		t.Fatalf("%s: the daemon's record of %s stands at revision %d with Dispatch status %q after the todo at revision %d; want the todo applied",
			label, childTodoChild, child.LastDispatchSeq, child.DispatchStatus, childTodoMoveSeq)
	}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: childTodoParent, Reload: true}); err != nil {
		t.Fatalf("%s: the daemon could not read %s after its child's todo: %v", label, childTodoParent, err)
	}
	if !applied {
		t.Fatalf("%s: the daemon's read of %s reached no decision", label, childTodoParent)
	}
	parent := childTodoRecord(t, st.Pool(), records, childTodoParent)
	local, err := work.readLocalTaskIssueFacts(ctx, childTodoParent)
	if err != nil {
		t.Fatal(err)
	}
	held, err := st.TaskTeamRun(ctx, childTodoParent)
	if err != nil {
		t.Fatal(err)
	}
	outcome := childTodoOutcome{StoppedBy: local.stoppedBy, Phase: parent.Phase, Generation: parent.Generation, Slotted: local.admitted,
		KeepsTeam: held == team, Decided: decided}
	keepsRunning := slices.Contains(decided, taskgraph.Action{Kind: taskgraph.Launch, Task: "unrelated", Attempt: childTodoAttempt})
	startsWaiting := slices.ContainsFunc(decided, func(action taskgraph.Action) bool { return action.Task == "waiting" })
	if outcome.StoppedBy != "" || outcome.Phase != phase.Implementing || !outcome.Slotted || !outcome.KeepsTeam || !keepsRunning || startsWaiting {
		t.Fatalf("%s: after the todo of %s its parent %s = %+v; want it unstopped at %s with its slot and team, unrelated kept on attempt %s, and waiting not started",
			label, childTodoChild, childTodoParent, outcome, phase.Implementing, childTodoAttempt)
	}
	return outcome
}

func childTodoRecord(t *testing.T, pool *store.Pool, records record.Store, key string) record.Issue {
	t.Helper()
	issue, err := store.ReadOnly(t.Context(), pool, "read the issue after the child's todo", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return records.Issue(ctx, tx, key)
	})
	if err != nil || issue == nil {
		t.Fatalf("read %s: %v (recorded %t)", key, err, issue != nil)
	}
	return *issue
}
