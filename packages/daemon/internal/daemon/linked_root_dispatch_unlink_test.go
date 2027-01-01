package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func newScratchCloseRoot(t *testing.T, linked bool) (*scratchDispatch, *dispatch.HTTPClient, *workflowRuntime, dispatch.WorkflowSnapshot) {
	t.Helper()
	const project, repo = "LEGION", "acme/widgets"
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	var issue string
	var parent *string
	if linked {
		key := createScratchDispatchIssue(t, board.base)
		var child scratchIssue
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "A linked issue running as its own tree", "parent": key, "repo": repo, "labels": []string{"legion"},
		}, &child, asPerson)
		issue, parent = child.Key, &key
	} else {
		issue = createScratchDispatchIssue(t, board.base, "legion")
	}
	row := movedByPerson(t, board.base, issue, "in_progress")
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	before, err := client.WorkflowSnapshot(t.Context(), issue)
	if err != nil || !before.Open || !before.Labeled || before.Parent != nil || before.Revision != row.LastSeq ||
		intake.ParentKey(row.Parent) != intake.ParentKey(parent) {
		t.Fatalf("Dispatch before close: row %+v, workflow %+v, error %v", row, before, err)
	}
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	pool, records, log := isolatedOutboxPool(t), record.NewStore(), quietLogger()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, log, workflowtest.Core)
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Tree: issue, Parent: parent, Project: project, Title: issue,
		HandedOver: true, Status: before.Status, DispatchStatus: before.Status, Repo: repo, GitHubRepo: repo, DefaultBranch: "main",
		Phase: phase.Verifying, Generation: 1, LastDispatchSeq: before.Revision, Rank: "U"})
	return board, client, &workflowRuntime{pool: pool, records: records, engine: engine, dispatch: client,
		dispatchProject: project, projectID: "legion", log: log, life: t.Context(), now: time.Now}, before
}

func TestScratchDispatchLinkedRootAfterReopenAndUnlink(t *testing.T) {
	t.Parallel()
	for _, delivery := range []string{"direct", "listing"} {
		t.Run(delivery, func(t *testing.T) {
			t.Parallel()
			board, client, w, before := newScratchCloseRoot(t, true)
			ctx, issue := t.Context(), before.Issue
			holdSlot(t, w.pool, issue)
			openTree(t, w.pool, before.Project, issue)
			w.admission = admit.New(w.records, w.engine, 1, before.Project, w.log)
			w.handlers = admit.Handlers(w.records, before.Project, w.engine, w.admission)
			queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			w.taskIssues, queue.lifecycleHandlers, queue.life = queue, w.handlers, ctx
			deliver := func(hint intake.IssueHint) {
				t.Helper()
				if err := queue.reconcile(ctx, hint); err != nil {
					t.Fatalf("deliver %s at revision %d: %v", hint.Kind, hint.Revision, err)
				}
			}
			answer, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: before.Revision})
			if err != nil || answer.Outcome != closedOutcome {
				t.Fatalf("Dispatch verified close = %+v, %v", answer, err)
			}
			deliver(scratchLinkedRootEvent(t, board.base, issue, answer.Revision, "issue.closed", "done", "status", "closed_at"))
			closed := recordOf(t, w.pool, w.records, issue)
			if closed.ClosedOnChecksAt == nil || closed.Parent == nil || closed.Phase != phase.Done || closed.LastDispatchSeq != answer.Revision {
				t.Fatalf("the daemon did not record the verified close of the linked root: %+v", closed)
			}
			reopened := movedByPerson(t, board.base, issue, "in_progress")
			deliver(scratchLinkedRootEvent(t, board.base, issue, reopened.LastSeq, "issue.updated", "in_progress", "status", "closed_at"))
			var detached scratchIssue
			dispatchCallAs(t, board.base, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"parent": nil}, &detached, asPerson)
			deliver(scratchLinkedRootEvent(t, board.base, issue, detached.LastSeq, "issue.updated", "in_progress", "parent"))
			if local := recordOf(t, w.pool, w.records, issue); local.Parent != nil || local.LastDispatchSeq != detached.LastSeq ||
				local.Generation != closed.Generation || local.DispatchStatus != "in_progress" {
				t.Fatalf("the unlink was not recorded before Todo: %+v", local)
			}
			todo := movedByPerson(t, board.base, issue, "todo")
			hint := scratchLinkedRootEvent(t, board.base, issue, todo.LastSeq, "issue.updated", "todo", "status")
			checkTodo := func(stage string) {
				t.Helper()
				got := recordOf(t, w.pool, w.records, issue)
				t.Logf("%s at Todo %d: generation=%d readmission=%d cursor=%d phase=%s parent=%q hold=%q verified close=%v",
					stage, todo.LastSeq, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.Phase,
					intake.ParentKey(got.Parent), got.StoppedBy, got.ClosedOnChecksAt)
				if got.Tree != issue || got.Parent != nil || got.Generation != 2 || got.ReadmittedSeq != todo.LastSeq ||
					got.LastDispatchSeq != todo.LastSeq || got.StoppedBy != "" || got.Phase != phase.Admitted ||
					got.Status != "todo" || got.DispatchStatus != "todo" ||
					got.ClosedOnChecksAt == nil || !got.ClosedOnChecksAt.Equal(*closed.ClosedOnChecksAt) {
					t.Fatalf("%s: want generation 2 admitted at Todo with the verified close retained: %+v", stage, got)
				}
			}
			listings := 1
			if delivery == "direct" {
				deliver(hint)
				checkTodo("after direct delivery")
				listings = 2
			}
			for listing := range listings {
				listed, err := client.ListIssues(ctx, before.Project, []string{"todo"})
				if err != nil || !slices.ContainsFunc(listed, func(row dispatch.IssueSummary) bool {
					return row.Key == issue && row.Status == "todo" && row.Parent == nil && row.LastSeq == todo.LastSeq
				}) {
					t.Fatalf("Dispatch listing does not show the unlinked Todo at revision %d: %v, %v", todo.LastSeq, listed, err)
				}
				if err := w.reconcileTaskAdmission(ctx, listed, false); err != nil {
					t.Fatal(err)
				}
				if _, err := w.applyOwedAdmissionPass(ctx, fmt.Sprintf("linked-root-reopen-%d", listing), intake.OwedPass{Since: time.Now()}); err != nil {
					t.Fatal(err)
				}
				(&gcRig{t: t, queue: queue}).settle()
				checkTodo(fmt.Sprintf("after listing %d", listing+1))
			}
		})
	}
}

func scratchLinkedRootEvent(t *testing.T, base, issue string, seq int64, kind, status string, changed ...string) intake.IssueHint {
	t.Helper()
	for _, event := range scratchEventsOf(t, base, issue) {
		if event.Seq != seq {
			continue
		}
		var payload struct {
			Status  string   `json:"status"`
			Changed []string `json:"changed"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil || event.Type != kind || payload.Status != status || event.ID <= 0 ||
			kind == "issue.updated" && (event.Actor.Kind != "user" || event.Actor.ID == "") {
			t.Fatalf("Dispatch event at revision %d = %+v, payload %s, error %v", seq, event, event.Payload, err)
		}
		for _, field := range []string{"status", "closed_at", "parent"} {
			if slices.Contains(payload.Changed, field) != slices.Contains(changed, field) {
				t.Fatalf("Dispatch event %d changed %v, want lifecycle changes %v", event.ID, payload.Changed, changed)
			}
		}
		t.Logf("Dispatch committed %s %d at revision %d by %s, status %s, changed %v", kind, event.ID, seq, event.Actor.Kind, status, payload.Changed)
		return intake.IssueHint{Issue: issue, Event: event.ID, Revision: seq, Kind: kind,
			ParentChanged: slices.Contains(changed, "parent"), Lifecycle: kind == "issue.updated" && status == "todo"}
	}
	t.Fatalf("Dispatch has no %s event for %s at revision %d", kind, issue, seq)
	return intake.IssueHint{}
}
