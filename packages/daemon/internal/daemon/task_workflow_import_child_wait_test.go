package daemon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAnImportedParentKeepsItsWaitOnItsOpenChildInDispatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const project, repo = "LEGION", "acme/widgets"
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	unrelated := createScratchDispatchIssue(t, board.base, "legion")
	issueUnder := func(title, parent string) string {
		t.Helper()
		fields := map[string]any{"project": project, "title": title, "repo": repo, "labels": []string{"legion"}}
		if parent != "" {
			fields["parent"] = parent
		}
		var created scratchIssue
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", fields, &created, asPerson)
		return created.Key
	}
	parent := issueUnder("A parent that waits on its open child", "")
	child := issueUnder("The open child", parent)
	iced := issueUnder("An iceboxed child of the unrelated issue", unrelated)
	for _, key := range []string{parent, child, unrelated} {
		movedByPerson(t, board.base, key, "in_progress")
	}
	movedByPerson(t, board.base, iced, "icebox")

	opened, err := store.Open(ctx, isolatedOutboxPool(t).Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Close)
	pool, records := opened.Pool(), record.NewStore()
	pool.UseProject(project)
	for _, issue := range []record.Issue{
		{Key: parent, Tree: parent, Project: project, Title: parent, HandedOver: true, Phase: phase.Admitted, Rank: "U"},
		{Key: child, Tree: parent, Parent: &parent, Project: project, Title: child, Phase: phase.Implementing, Rank: "V"},
		{Key: unrelated, Tree: unrelated, Project: project, Title: unrelated, HandedOver: true, Phase: phase.Admitted, Rank: "W"},
	} {
		issue.Status, issue.DispatchStatus, issue.Generation = "in_progress", "in_progress", 1
		issue.Repo, issue.GitHubRepo, issue.DefaultBranch = repo, repo, "main"
		putOutboxIssue(t, pool, records, issue)
	}
	mirror := func(key, status, under string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent)
			values ($1, $2, $3, '{}', 3, $4)`, key, project, status, under); err != nil {
			t.Fatalf("mirror %s as the release before saw it: %v", key, err)
		}
	}
	mirror(child, "in_progress", parent)
	mirror(iced, "icebox", unrelated)
	for _, key := range []string{parent, child, unrelated} {
		if _, err := pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			values ($1, $2, $3, 1, '[]', '{}')`, key, project, uuid.NewString()); err != nil {
			t.Fatalf("stage the import of %s: %v", key, err)
		}
	}

	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	w := &workflowRuntime{pool: pool, records: records, engine: new(workflow.Engine), dispatch: client, dispatchProject: project,
		projectID: "legion", log: quietLogger(), life: ctx, now: time.Now, defaultTaskRoles: []taskgraph.Role{
			{Name: "planner", Type: "planning"}, {Name: "implementer", Type: "implementation"},
			{Name: "tester", Type: "testing"}, {Name: "reviewer", Type: "review", Together: true},
		}}
	workflowOf := func(key string) dispatch.WorkflowSnapshot {
		t.Helper()
		view, err := client.WorkflowSnapshot(ctx, key)
		if err != nil || view.Issue != key {
			t.Fatalf("read the workflow of %s: %+v, %v", key, view, err)
		}
		return view
	}
	slotOf := func(view dispatch.WorkflowSnapshot, id string) dispatch.WorkflowTaskSlot {
		for _, slot := range view.Tasks {
			if slot.ID == id {
				return slot
			}
		}
		return dispatch.WorkflowTaskSlot{}
	}
	boundTasks := func(plan *dispatch.WorkflowPlan) []string {
		var bound []string
		if plan != nil {
			for _, task := range plan.Tasks {
				if task.ChildIssue != "" {
					bound = append(bound, task.ID+" "+task.ChildIssue)
				}
			}
		}
		return bound
	}
	staged := func(key string) (store.TaskWorkflowImportStage, dispatch.TaskWorkflowImport) {
		t.Helper()
		stage, err := store.ReadTaskWorkflowImport(ctx, pool, key)
		var sent dispatch.TaskWorkflowImport
		if err != nil || !stage.Imported || json.Unmarshal(stage.Payload, &sent) != nil {
			t.Fatalf("read the import of %s: %+v, %v", key, stage, err)
		}
		return stage, sent
	}
	var team string
	actions := func(view dispatch.WorkflowSnapshot) []string {
		facts, _, _ := taskGraphInputs(view, taskIssueFacts{admitted: true, generation: 1}, team, time.Now())
		var acted []string
		for _, action := range taskgraph.Decide(facts) {
			switch action.Kind {
			case taskgraph.SelectDefault:
				acted = append(acted, "select the default plan")
			case taskgraph.Launch:
				acted = append(acted, "launch "+action.Task)
			case taskgraph.RequestClose:
				acted = append(acted, "close")
			}
		}
		return acted
	}

	if err := w.prepareTaskWorkflow(ctx, parent); err != nil {
		t.Fatalf("import %s: %v", parent, err)
	}
	first, sent := staged(parent)
	team = sent.TeamRun
	delegated := "child-" + strings.ToLower(child)
	view, childView := workflowOf(parent), workflowOf(child)
	slot := slotOf(view, delegated)
	if len(view.Children) != 1 || view.Children[0].Issue != child || slot.Child == nil || slot.Child.Issue != child || !slot.Child.Open ||
		childView.Parent == nil || childView.Parent.Issue != parent || childView.Parent.TaskKey != slot.Key {
		t.Fatalf("Dispatch holds no wait of %s on its open child %s: children %+v, slot %+v, the child's parent %+v",
			parent, child, view.Children, slot, childView.Parent)
	}
	if acted := actions(view); len(acted) != 0 {
		t.Fatalf("B would %v for %s while its child %s is open, want nothing", acted, parent, child)
	}
	if bound := boundTasks(view.Plan); !slices.Equal(bound, []string{delegated + " " + child}) {
		t.Fatalf("the selected plan of %s binds %v, want the one task %s bound to %s", parent, bound, delegated, child)
	}

	for _, key := range []string{child, unrelated} {
		err := w.prepareTaskWorkflow(ctx, key)
		var sentOther dispatch.TaskWorkflowImport
		if err == nil {
			_, sentOther = staged(key)
		}
		other := workflowOf(key)
		if err != nil || sentOther.Plan != nil || other.Plan != nil || len(other.Children) != 0 || len(other.Admission.BlockedBy) != 0 {
			t.Fatalf("the work of %s gained a wait: import %+v, plan %+v, children %+v, blocked by %v, error %v",
				key, sentOther.Plan, other.Plan, other.Children, other.Admission.BlockedBy, err)
		}
	}

	later := issueUnder("A child opened after the first conversion", parent)
	movedByPerson(t, board.base, later, "in_progress")
	mirror(later, "in_progress", parent)
	events := scratchEventsOf(t, board.base, parent)
	again, err := client.ImportTaskWorkflow(ctx, parent, first.Payload)
	if err != nil || again.ID != first.ID || again.Plan != sent.Plan.ID {
		t.Fatalf("the replay of the import of %s answered %+v, %v, want the receipt of import %s and plan %s", parent, again, err, first.ID, sent.Plan.ID)
	}
	if _, err := pool.Exec(ctx, `update task_workflow_imports set imported_at = null, receipt = null where issue = $1`, parent); err != nil {
		t.Fatal(err)
	}
	err = w.prepareTaskWorkflow(ctx, parent)
	var replayed store.TaskWorkflowImportStage
	if err == nil {
		replayed, _ = staged(parent)
	}
	view = workflowOf(parent)
	if err != nil || !bytes.Equal(replayed.Payload, first.Payload) || !slices.Equal(boundTasks(view.Plan), []string{delegated + " " + child}) {
		t.Fatalf("the replays of the import of %s changed its wait: error %v, the plan binds %v, the payload changed %t",
			parent, err, boundTasks(view.Plan), !bytes.Equal(replayed.Payload, first.Payload))
	}
	requireEventsUnchanged(t, board.base, parent, "the replays of its import", events)

	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: child})
	closed, err := client.RequestClose(ctx, child, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: workflowOf(child).Revision})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("the verified close of %s = %+v, %v", child, closed, err)
	}
	view = workflowOf(parent)
	slot, planner := slotOf(view, delegated), slotOf(view, "planner")
	if slot.Child == nil || slot.Child.Open || slot.Child.Status != "done" {
		t.Fatalf("the wait of %s did not end at the verified close of %s: slot %+v", parent, child, slot)
	}
	if acted := actions(view); !slices.Equal(acted, []string{"launch " + planner.Key}) {
		t.Fatalf("after the close of %s, B would %v for %s, want only the launch of its planner %q: slots %+v",
			child, acted, parent, planner.Key, view.Tasks)
	}
	t.Logf("read back: %s waited on %s through its bound task %s, the replays kept one binding, and the close of %s readied %s",
		parent, child, slot.Key, child, planner.Key)
}
