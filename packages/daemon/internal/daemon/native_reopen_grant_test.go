package daemon

import (
	"context"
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
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestANativeReopenGrantsOnlyTheRequestedImplementation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, issue, "in_progress")
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	documents := &personHandoverRig{t: t, baseURL: board.base}
	const priorGeneration, nextGeneration = 3, 4
	const delivered = ":::plan_task{#a merges=\"true\"}\nBuild the widget.\n:::\n"
	needA := dispatch.DocumentRef(issue, false, "plan-md") + "#b-a"
	successor := "\n:::plan_task{#x needs=\"" + needA + "\"}\nHandle the empty widget.\n:::\n"
	artifact := documents.writeDocument(issue, "plan.md", delivered)
	a := dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: new(true), Needs: []string{}, Text: "Build the widget."}
	selectPlan := func(generation uint64, version int, tasks ...dispatch.WorkflowTask) dispatch.WorkflowPlan {
		t.Helper()
		plan, err := client.PutTaskPlan(ctx, issue, uuid.NewString(), dispatch.TaskPlanWrite{Generation: generation,
			Source: record.PlanSourceOwner, PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: version}, Tasks: tasks})
		if err != nil {
			t.Fatalf("select plan version %d for %s: %v", version, issue, err)
		}
		return plan
	}
	first := selectPlan(priorGeneration, 1, a)
	aKey := typedPlanSlot(t, readTypedPlan(t, client, issue), "a").Key
	attempt, receipt := uuid.NewString(), uuid.NewString()
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	seedReopenDelivery(t, board, issue, first.ID, aKey, attempt, receipt)
	beforeClose := readTypedPlan(t, client, issue)

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: issue, Tree: issue, Project: "LEGION", Title: issue,
			Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Rank: "U", HandedOver: true,
			Generation: priorGeneration, Phase: phase.Verifying, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: beforeClose.Revision})
	}); err != nil {
		t.Fatalf("seed %s before its verified close: %v", issue, err)
	}
	work := &workflowRuntime{pool: pool, dispatch: client, dispatchProject: "LEGION", records: records, engine: engine, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(records, "LEGION", engine, admission)
	reconcile := func(hint intake.IssueHint) {
		t.Helper()
		if err := queue.reconcile(ctx, hint); err != nil {
			t.Fatalf("reconcile %s at revision %d: %v", issue, hint.Revision, err)
		}
	}
	eventAfter := func(typ string, after int64) intake.IssueHint {
		t.Helper()
		var hint intake.IssueHint
		for _, event := range scratchEventsOf(t, board.base, issue) {
			if event.Type != typ || event.Seq <= after {
				continue
			}
			if hint.Event != 0 {
				t.Fatalf("expected one %s for %s after %d, found events %d and %d", typ, issue, after, hint.Event, event.ID)
			}
			hint = intake.IssueHint{Issue: issue, Revision: event.Seq, Kind: event.Type, Event: event.ID}
		}
		if hint.Event == 0 {
			t.Fatalf("Dispatch recorded no %s for %s after %d", typ, issue, after)
		}
		return hint
	}
	closed, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: beforeClose.Revision})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("verified close with a delivered a = %+v, %v", closed, err)
	}
	closeHint := eventAfter("issue.closed", beforeClose.Revision)
	reconcile(closeHint)
	reconcile(closeHint)
	if local := recordOf(t, pool, records, issue); !local.VerifiedClosedRoot() || local.Generation != priorGeneration || local.Readmitted() != nil {
		t.Fatalf("a verified close and its replay changed admission of %s: %+v", issue, local)
	}

	setDispatchStatus(t, board.base, issue, "todo")
	todo := eventAfter("issue.updated", closeHint.Revision)
	todo.Lifecycle = true
	if updated := documents.writeDocument(issue, "plan.md", delivered+successor); updated != artifact {
		t.Fatalf("the new plan is on document %s, want the original document %s", updated, artifact)
	}
	x := dispatch.WorkflowTask{ID: "x", Role: "implementer", Needs: []string{needA}, Text: "Handle the empty widget."}
	selected := selectPlan(nextGeneration, 2, a, x)
	waiting := typedPlanSlot(t, readTypedPlan(t, client, issue), "x")
	if waiting.Attempt != "" || waiting.LaunchReady || waiting.Cancelled {
		t.Fatalf("the requested task took a run before admission: %+v", waiting)
	}
	reconcile(todo)
	reconcile(todo)
	started := recordOf(t, pool, records, issue)
	if started.Generation != nextGeneration || started.NextChange != nextGeneration || started.NextChanges != 1 {
		t.Fatalf("the authorized reopen of %s left %+v, want one change at generation %d", issue, started, nextGeneration)
	}
	if move := started.Readmitted(); move == nil || move.Issue != issue || move.Seq != todo.Revision {
		t.Fatalf("the change of %s recorded readmission %+v, want its authorized move at %d", issue, move, todo.Revision)
	}
	current := readTypedPlan(t, client, issue)
	if current.Plan == nil || current.Plan.ID != selected.ID || current.Plan.Generation != nextGeneration ||
		current.Plan.Source != record.PlanSourceOwner || current.Plan.ArtifactID == nil || *current.Plan.ArtifactID != artifact ||
		current.Plan.Version == nil || *current.Plan.Version != 2 || len(current.Plan.Tasks) != 2 {
		t.Fatalf("the reopen changed the owner's generation-%d plan: %+v", nextGeneration, current.Plan)
	}
	if i := slices.IndexFunc(current.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == "x" }); i < 0 || !slices.Equal(current.Plan.Tasks[i].Needs, []string{needA}) {
		t.Fatalf("the selected plan of %s lost x's dependency on a: %+v", issue, current.Plan.Tasks)
	}
	if got := typedPlanSlot(t, current, "a"); got.Key != aKey || got.Attempt != attempt || got.Ready || got.LaunchReady || got.Cancelled {
		t.Fatalf("the reopen restarted a or replaced its settled slot: %+v", got)
	}
	if got, found := taskAttemptOf(current, attempt); !found || !got.Delivered || got.Report == nil || got.Report.ID != receipt || len(got.Launches) != 1 {
		t.Fatalf("the reopen lost a's completed attempt or report %s: %+v", receipt, got)
	}
	if got := typedPlanSlot(t, current, "x"); got.Key != waiting.Key || got.Attempt != "" || got.LaunchReady || got.Cancelled {
		t.Fatalf("the new change holds x at %+v, want the same waiting task", got)
	}
	setDispatchStatus(t, board.base, issue, "in_progress")
	runnable := readTypedPlan(t, client, issue)
	done, requested := typedPlanSlot(t, runnable, "a"), typedPlanSlot(t, runnable, "x")
	if done.Ready || done.LaunchReady || !requested.Ready || requested.Attempt != "" || len(requested.DependencyInputs) != 0 {
		t.Fatalf("after admission, want a still complete and x ready with no external dependency evidence: a %+v, x %+v", done, requested)
	}
	for _, slot := range runnable.Tasks {
		if slot.Key == requested.Key || !slot.Ready && !slot.LaunchReady {
			continue
		}
		// Dispatch may offer a retrospective for a's completed delivery.
		if slot.Role != "retro" || slot.Serves == nil || *slot.Serves != aKey {
			t.Fatalf("after admission, Dispatch offered work besides x and a's retrospective: %+v", slot)
		}
	}
	grant, err := client.TakeTask(ctx, issue, requested.Key, dispatch.TaskTake{TeamRun: uuid.NewString(),
		RequestID: uuid.NewString(), ReadinessRevision: requested.ReadinessRevision, DependencyInputs: requested.DependencyInputs})
	if err != nil || grant.Task != requested.Key || grant.Attempt == "" {
		t.Fatalf("take of the requested task x = %+v, %v", grant, err)
	}
	taken := readTypedPlan(t, client, issue)
	wantInputs := []dispatch.WorkflowInput{{Attempt: attempt}}
	if got, found := taskAttemptOf(taken, grant.Attempt); !found || got.Task != "x" || got.TaskKey != waiting.Key ||
		!slices.Equal(got.Inputs, wantInputs) {
		t.Fatalf("the granted x = %+v, want exactly a's original attempt as input: %+v", got, wantInputs)
	}
	if got := typedPlanSlot(t, taken, "a"); got.Attempt != attempt || got.Ready || got.LaunchReady {
		t.Fatalf("taking x brought back completed a: %+v", got)
	}
}

func seedReopenDelivery(t *testing.T, board *scratchDispatch, issue, plan, key, attempt, receipt string) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatalf("read scratch Dispatch database: %v", err)
	}
	defer conn.Close(ctx)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		const repositoryID, pullID = 427, 427000000042
		var head string
		if err := tx.QueryRow(ctx, `update pull_request_heads
			set pull_repository_id = $2, pull_request_id = $3, event_at = now(), verified_head_repository = repo,
			    verified_repository_head_sha = head_sha, verified_repository_event_at = now()
			where issue_key = $1 and repo = 'acme/widgets' and number = 42 returning head_sha`,
			issue, repositoryID, pullID).Scan(&head); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ($1, $2, $3, 'a', gen_random_uuid(), 'LEGION', $4, 1, '{"id":"a","role":"implementer"}')`, issue, attempt, key, plan); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
			values ($1, $2::uuid, 1, $2::uuid::text, 'task', 0, 1, 'widget-worker', gen_random_uuid(), now())`, issue, attempt); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into workflow_run_reports
			(id, issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, result_pull_request, pull_repository_id, pull_request_id)
			values ($1, $2, $3, 1, 'Built the widget.', 'pass', $4, '{}', '{"repository":"acme/widgets","number":42}', $5, $6)`,
			receipt, issue, attempt, head, repositoryID, pullID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `update workflow_task_slots set attempt = $3
			where issue_key = $1 and task_key = $2 returning task_key`, issue, key, attempt).Scan(&key)
	}); err != nil {
		t.Fatalf("seed a's delivered attempt of %s: %v", issue, err)
	}
}
