package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func checkClosedRootStory(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	const project, repo, base = "LEGION", "acme/widgets", "main"
	const priorGeneration, nextGeneration = 3, 4
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "Scratch Legion"}, nil, asPerson)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	documents := &personHandoverRig{t: t, baseURL: board.base}
	var created scratchIssue
	dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "A Legion root whose delivered plan closes it", "labels": []string{"legion"}, "repo": repo,
		"spec": "# Spec\n\nBuild the widget, and handle an empty widget in a later change.\n",
	}, &created, asPerson)
	root, spec := created.Key, created.PrimaryArtifactID
	setDispatchStatus(t, board.base, root, "in_progress")
	approved := documents.approve(spec).Version

	const delivered = ":::plan_task{#a merges=\"true\"}\nBuild the widget.\n:::\n"
	artifact := documents.writeDocument(root, "plan.md", delivered)
	a := dispatch.WorkflowTask{ID: "a", Role: "implementer", Merges: new(true), Needs: []string{}, Text: "Build the widget."}
	first, err := client.PutTaskPlan(ctx, root, uuid.NewString(), dispatch.TaskPlanWrite{Generation: priorGeneration,
		Source: record.PlanSourceOwner, PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 1}, Tasks: []dispatch.WorkflowTask{a}})
	if err != nil {
		t.Fatalf("select the plan of %s: %v", root, err)
	}
	aKey := typedPlanSlot(t, readTypedPlan(t, client, root), "a").Key
	attempt, receipt := uuid.NewString(), uuid.NewString()
	merge := record.Merge{Number: 42, Head: fmt.Sprintf("%040x", 42), SHA: fmt.Sprintf("%040x", 1000),
		Base: base, Repo: repo, MergedAt: time.Now().UTC().Truncate(time.Microsecond)}
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: root, commit: merge.SHA})
	seedReopenDelivery(t, board, root, first.ID, aKey, attempt, receipt, merge.Head)
	beforeClose := readTypedPlan(t, client, root)

	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	architect := mustClaimToken(t, root, claim.RoleArchitect)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		local := record.Issue{Key: root, Tree: root, Project: project, Title: root,
			Repo: repo, GitHubRepo: repo, DefaultBranch: base, Rank: "U", HandedOver: true,
			Generation: priorGeneration, Phase: phase.Verifying, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: beforeClose.Revision}
		if err := recordtest.WriteIssue(ctx, tx, records, local); err != nil {
			return err
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: root, Step: record.DesignStepSpec,
			ArtifactID: spec, LatestVersion: approved, ApprovedVersion: &approved, EverOpened: true}); err != nil {
			return err
		}
		if _, err := records.PutMergeSnapshot(ctx, tx, root, merge); err != nil {
			return err
		}
		if err := records.DeletePlan(ctx, tx, root, priorGeneration); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: root, Generation: priorGeneration, Version: 1, ArtifactID: artifact,
			Source: record.PlanSourceOwner, GivenBy: architect, GivenAt: time.Now().UTC().Add(-time.Hour)}
		tasks := []record.PlanTask{{Issue: root, Generation: priorGeneration, Task: "a", PlanVersion: 1, BlockText: "Build the widget.",
			Merges: true, State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}}}
		steps := []record.PlanStep{
			{Issue: root, Generation: priorGeneration, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: root, Generation: priorGeneration, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
		}
		return records.PutPlan(ctx, tx, version, tasks, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the daemon's record of %s before its close: %v", root, err)
	}
	queue := storyTaskQueue(t, pool, records, client, project)
	hintAfter := func(kind string, after int64) intake.IssueHint {
		t.Helper()
		var hint intake.IssueHint
		for _, event := range scratchEventsOf(t, board.base, root) {
			if event.Type != kind || event.Seq <= after {
				continue
			}
			if hint.Event != 0 {
				t.Fatalf("want one %s of %s after %d, found events %d and %d", kind, root, after, hint.Event, event.ID)
			}
			hint = intake.IssueHint{Issue: root, Revision: event.Seq, Kind: event.Type, Event: event.ID}
		}
		if hint.Event == 0 {
			t.Fatalf("Dispatch recorded no %s of %s after %d", kind, root, after)
		}
		return hint
	}

	closed, err := client.RequestClose(ctx, root, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: beforeClose.Revision})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("the daemon's close of %s with its plan delivered answered %+v, %v, want it closed", root, closed, err)
	}
	closeHint := hintAfter("issue.closed", beforeClose.Revision)
	if err := queue.reconcile(ctx, closeHint); err != nil {
		t.Fatalf("reconcile the close of %s: %v", root, err)
	}
	if local := recordOf(t, pool, records, root); !local.VerifiedClosedRoot() || local.Generation != priorGeneration {
		t.Fatalf("the daemon's record of %s after its verified close: %+v, want a verified close at generation %d", root, local, priorGeneration)
	}

	setDispatchStatus(t, board.base, root, "todo")
	todo := hintAfter("issue.updated", closeHint.Revision)
	todo.Lifecycle = true
	if err := queue.reconcile(ctx, todo); err != nil {
		t.Fatalf("reconcile the person's reopen of %s: %v", root, err)
	}
	started := recordOf(t, pool, records, root)
	if started.Generation != nextGeneration || started.NextChange != nextGeneration || started.NextChanges != 1 || started.Parent != nil {
		t.Fatalf("the person's reopen of the root %s left generation %d, next change %d of %d under %v, want one next change at generation %d",
			root, started.Generation, started.NextChange, started.NextChanges, started.Parent, nextGeneration)
	}
	if move := started.Readmitted(); move == nil || move.Seq != todo.Revision {
		t.Errorf("the next change of %s names the move %+v, want the person's reopen at %d", root, move, todo.Revision)
	}
	var carried *record.StoredPlan
	var requests []record.Defect
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if carried, err = records.Plan(ctx, tx, root, nextGeneration); err != nil {
			return err
		}
		open, err := records.OpenDefects(ctx, tx, root)
		for _, defect := range open {
			if defect.Kind == record.DefectKindRequest {
				requests = append(requests, defect)
			}
		}
		return err
	}); err != nil {
		t.Fatalf("read the next change of %s: %v", root, err)
	}
	if carried != nil {
		t.Errorf("the next change of %s has a plan before its requested work is planned: %+v", root, carried.Version)
	}
	if len(requests) != 1 || requests[0].CarriedBy != nextGeneration {
		t.Errorf("the next change of %s carries the requests %+v, want the person's request alone, carried by generation %d", root, requests, nextGeneration)
	}
	for _, start := range storyStarts(t, pool, root) {
		if strings.HasPrefix(start, string(claim.RoleImplementer)+"/") || strings.HasPrefix(start, string(claim.RoleReviewer)+"/") {
			t.Errorf("the reopen of %s queued the start %q for its completed plan before its requested work is planned", root, start)
		}
	}

	needA := dispatch.DocumentRef(root, false, "plan-md") + "#b-a"
	documents.writeDocument(root, "plan.md", delivered+"\n:::plan_task{#x needs=\""+needA+"\"}\nHandle the empty widget.\n:::\n")
	x := dispatch.WorkflowTask{ID: "x", Role: "implementer", Needs: []string{needA}, Text: "Handle the empty widget."}
	if _, err := client.PutTaskPlan(ctx, root, uuid.NewString(), dispatch.TaskPlanWrite{Generation: nextGeneration,
		Source: record.PlanSourceOwner, PlanDocument: &dispatch.PlanDocument{ArtifactID: artifact, Version: 2}, Tasks: []dispatch.WorkflowTask{a, x}}); err != nil {
		t.Fatalf("select the requested work of %s: %v", root, err)
	}
	queue = storyTaskQueue(t, pool, records, client, project)
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: root, Revision: readTypedPlan(t, client, root).Revision, Reload: true}); err != nil {
		t.Fatalf("reconcile the planned change of %s after a restart: %v", root, err)
	}
	if local := recordOf(t, pool, records, root); local.Generation != nextGeneration || local.NextChanges != 1 {
		t.Errorf("the planned change of %s left generation %d with %d next changes, want generation %d with one", root, local.Generation, local.NextChanges, nextGeneration)
	}
	setDispatchStatus(t, board.base, root, "in_progress")
	runnable := readTypedPlan(t, client, root)
	done, requested := typedPlanSlot(t, runnable, "a"), typedPlanSlot(t, runnable, "x")
	if done.Key != aKey || done.Attempt != attempt || done.Ready || done.LaunchReady || !requested.Ready || requested.Attempt != "" {
		t.Errorf("after the reopen of the root %s Dispatch holds a %+v and x %+v, want a's delivered attempt kept and x alone ready", root, done, requested)
	}
	for _, slot := range runnable.Tasks {
		if slot.Key != requested.Key && slot.Key != done.Key && (slot.Ready || slot.LaunchReady) && (slot.Role != "retro" || slot.Serves == nil || *slot.Serves != aKey) {
			t.Errorf("after the reopen of the root %s Dispatch offers %+v besides the requested work", root, slot)
		}
	}
}
