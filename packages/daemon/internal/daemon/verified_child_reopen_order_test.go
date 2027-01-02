package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestScratchDispatchChildTodoAfterVerifiedCloseAndReopen(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"in_progress", "backlog"} {
		for _, delivery := range []string{"direct", "listing"} {
			t.Run(status+"/"+delivery, func(t *testing.T) {
				t.Parallel()
				r := newBacklogReopenRigOf(t, true)
				ctx, w := r.ctx, r.w
				dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v2/projects/"+w.dispatchProject,
					map[string]string{"default_repository": "acme/widgets"}, nil, asPerson)
				dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.issue,
					map[string]any{"labels": []string{dispatch.LegionLabel}}, nil, asPerson)
				before, _ := r.read()
				if before.Parent == nil || !before.Labeled || !before.Open || before.Status != "in_progress" {
					t.Fatalf("Dispatch did not show a labeled child bound to a running parent: %+v", before)
				}
				parent := before.Parent.Issue
				putOutboxIssue(t, w.pool, w.records, record.Issue{Key: parent, Tree: parent, Project: before.Project, Title: parent,
					HandedOver: true, Status: "in_progress", DispatchStatus: "in_progress", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
					DefaultBranch: "main", Phase: phase.Implementing, Generation: 1, Rank: "U"})
				openTree(t, w.pool, before.Project, parent)
				if _, err := w.pool.Exec(ctx, `update issues set parent = $1, tree = $1, phase = 'verifying', handed_over = true,
					last_dispatch_seq = $3, dispatch_status = 'in_progress', repo = 'acme/widgets', github_repo = 'acme/widgets', default_branch = 'main'
					where key = $2`, parent, r.issue, before.Revision); err != nil {
					t.Fatal(err)
				}
				w.engine = workflow.New(w.records, workflow.Config{Project: before.Project, Repositories: testRepositories}, w.log, workflowtest.Core)
				w.admission = admit.New(w.records, w.engine, 2, before.Project, w.log)
				w.handlers = admit.Handlers(w.records, before.Project, w.engine, w.admission)
				w.life, r.queue.life, r.queue.lifecycleHandlers = ctx, ctx, w.handlers

				db, err := pgx.Connect(ctx, r.board.database)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close(ctx)
				closeHint := intake.IssueHint{Issue: r.issue, Revision: before.Revision + 1, Kind: "issue.closed", Lifecycle: true}
				closedAt := time.Now().UTC().Truncate(time.Microsecond)
				if err := pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
					payload := map[string]any{"key": r.issue, "status": "done", "parent": parent, "closed_at": closedAt,
						"close": map[string]string{"disposition": "verified", "request_id": uuid.NewString()}}
					if err := tx.QueryRow(ctx, `insert into events(issue_key, seq, type, actor, payload, notify)
						values ($1, $2, 'issue.closed', jsonb_build_object('kind','session','id',$3::text), $4, false) returning id`,
						r.issue, closeHint.Revision, dispatch.DaemonSession(r.issue), payload).Scan(&closeHint.Event); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `update issues set status = 'done', closed_at = $2, last_seq = $3 where key = $1`,
						r.issue, closedAt, closeHint.Revision)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				r.receive(closeHint)
				closed := recordOf(t, w.pool, w.records, r.issue)
				if closed.ClosedOnChecksAt == nil || !closed.ClosedOnChecksAt.Equal(closedAt) ||
					closed.Generation != 1 || closed.Phase != phase.Done || closed.LastDispatchSeq != closeHint.Revision {
					t.Fatalf("the child did not record its verified close: %+v", closed)
				}
				first := r.move(status)
				shown, err := r.client.ReadCloseState(ctx, r.issue)
				if err != nil || shown.State != "open" || shown.Revision != first.Revision {
					t.Fatalf("%s did not clear the verified close at revision %d: %+v, %v", status, first.Revision, shown, err)
				}
				r.receive(first)
				todo := r.move("todo")
				change, _, err := intake.ReadTaskIssueChange(ctx, r.client.IssueEvent, todo)
				if err != nil || !change.Resumed || change.Reopened {
					t.Fatalf("Todo must resume the child after the close was already cleared: %+v, %v", change, err)
				}
				if delivery == "direct" {
					r.receive(todo)
				} else {
					listed, err := r.client.ListIssues(ctx, before.Project, nil)
					if err != nil || !slices.ContainsFunc(listed, func(row dispatch.IssueSummary) bool {
						return row.Key == r.issue && row.Status == "todo" && row.LastSeq == todo.Revision
					}) {
						t.Fatalf("Dispatch did not list the child at Todo revision %d: %+v, %v", todo.Revision, listed, err)
					}
					if err := w.reconcileTaskAdmission(ctx, listed, false); err != nil {
						t.Fatal(err)
					}
					if _, err := w.applyOwedAdmissionPass(ctx, "child-reopened-before-todo", intake.OwedPass{Since: time.Now()}); err != nil {
						t.Fatal(err)
					}
					(&gcRig{t: t, queue: r.queue}).settle()
				}
				got := recordOf(t, w.pool, w.records, r.issue)
				t.Logf("close %d, %s %d, Todo %d: generation=%d readmission=%d cursor=%d phase=%s status=%s dispatch_status=%s stopped_by=%q",
					closeHint.Revision, status, first.Revision, todo.Revision, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq,
					got.Phase, got.Status, got.DispatchStatus, got.StoppedBy)
				if got.Tree != parent || intake.ParentKey(got.Parent) != parent || got.Generation != 2 || got.LastDispatchSeq != todo.Revision ||
					got.ReadmittedSeq != todo.Revision || got.StoppedBy != "" || got.Phase != phase.Admitted ||
					got.Status != "todo" || got.DispatchStatus != "todo" {
					t.Fatalf("child did not start a second generation at Todo: %+v", got)
				}
			})
		}
	}
}

type childCurrentFactsDispatch struct{ *dispatch.HTTPClient }

func (childCurrentFactsDispatch) EventsPage(context.Context, string, int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{}, errors.New("child event ranges are unavailable")
}

func (childCurrentFactsDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, errors.New("child event ranges are unavailable")
}

func TestScratchDispatchControllerTodoRecoversAnUnboundChildsMissedPark(t *testing.T) {
	t.Parallel()
	const project, repo = "LEGION", "acme/widgets"
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	parent := createScratchDispatchIssue(t, board.base, dispatch.LegionLabel)
	parentRunning := movedByPerson(t, board.base, parent, "in_progress")
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	if _, err := client.PutTaskPlan(ctx, parent, workflow.PlanID(parent, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner",
		Tasks: []dispatch.WorkflowTask{{ID: "another-task", Role: "implementer", Needs: []string{}}},
	}); err != nil {
		t.Fatal(err)
	}
	var child scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Child omitted by the parent's plan", "parent": parent, "repo": repo,
		"labels": []string{dispatch.LegionLabel},
	}, &child, asPerson)
	running := movedByPerson(t, board.base, child.Key, "in_progress")
	pool, records, log := isolatedOutboxPool(t), record.NewStore(), quietLogger()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, log, workflowtest.Core)
	for _, row := range []scratchIssue{parentRunning, running} {
		putOutboxIssue(t, pool, records, record.Issue{Key: row.Key, Tree: parent, Parent: row.Parent, Project: project,
			Title: row.Key, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Phase: phase.Implementing,
			Generation: 1, LastDispatchSeq: row.LastSeq, Rank: "U", Repo: repo, GitHubRepo: repo, DefaultBranch: "main"})
	}
	openTree(t, pool, project, parent)
	w := &workflowRuntime{pool: pool, records: records, engine: engine, dispatch: childCurrentFactsDispatch{client},
		dispatchProject: project, projectID: "legion", log: log, now: time.Now, life: ctx}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues, queue.lifecycleHandlers, queue.life = queue, []intake.Handler{engine}, ctx
	park := movedByPerson(t, board.base, child.Key, "backlog")
	todo := movedByPerson(t, board.base, child.Key, "todo")
	db, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var actor string
	if err := db.QueryRow(ctx, `update events set actor = '{"kind":"session","id":"controller"}',
		payload = payload || '{"status_role":"controller"}' where issue_key = $1 and seq = $2
		and type = 'issue.updated' and payload->>'status' = 'todo' returning actor->>'id'`, child.Key, todo.LastSeq).Scan(&actor); err != nil {
		t.Fatalf("attribute the stored Todo to the controller: %v", err)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, child.Key)
	if err != nil || actor != "controller" || snapshot.Parent != nil || todo.Parent == nil || *todo.Parent != parent ||
		snapshot.Revision != todo.LastSeq || park.LastSeq >= todo.LastSeq {
		t.Fatalf("unexpected child history: park %+v, Todo %+v, workflow %+v, actor %q, error %v", park, todo, snapshot, actor, err)
	}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: child.Key, Revision: todo.LastSeq, Reload: true}); err != nil {
		t.Fatal(err)
	}
	got := recordOf(t, pool, records, child.Key)
	t.Logf("park %d, controller Todo %d: generation=%d readmission=%d cursor=%d phase=%s status=%s hold=%q",
		park.LastSeq, todo.LastSeq, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, got.Phase, got.Status, got.StoppedBy)
	if got.Tree != parent || got.Generation != 2 || got.ReadmittedSeq != todo.LastSeq || got.LastDispatchSeq != todo.LastSeq || got.StoppedBy != "" {
		t.Fatalf("the missed park was not cleared by the controller's Todo: %+v", got)
	}
}
