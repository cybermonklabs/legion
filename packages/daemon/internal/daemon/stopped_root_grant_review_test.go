package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestCheckedPromotionKeepsACommittedReviewWithoutItsHint(t *testing.T) {
	t.Parallel()
	testCheckedPromotionKeepsCommittedReview(t, true)
}

func TestCheckedPromotionKeepsTheFirstReviewWithoutItsHint(t *testing.T) {
	t.Parallel()
	testCheckedPromotionKeepsCommittedReview(t, false)
}

func testCheckedPromotionKeepsCommittedReview(t *testing.T, priorApproval bool) {
	t.Helper()
	r := newEarlierRelease(t)
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v2/projects/LEGION",
		map[string]any{"default_repository": "acme/widgets"}, nil, asPerson)
	root := r.issue(t, "File the audit report", "todo")
	path := "/api/v2/issues/" + root.Key
	dispatchCallAs(t, r.board.base, http.MethodPatch, path, map[string]any{"status": "backlog"}, nil, asPerson)
	if priorApproval {
		r.approve(t, r.row(t, root.Key))
	}
	dispatchCallAs(t, r.board.base, http.MethodPatch, path, map[string]any{"status": "todo"}, nil, asPerson)
	before := r.row(t, root.Key)
	snapshot, err := r.client.WorkflowSnapshot(t.Context(), root.Key)
	if err != nil || snapshot.Lifecycle == nil || snapshot.Lifecycle.Resumed == nil || snapshot.Lifecycle.Resumed.Seq != before.LastSeq {
		t.Fatalf("premise: Dispatch must confirm the person's readmission at %d: %+v, %v", before.LastSeq, snapshot.Lifecycle, err)
	}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	recordOutboxWrites(t, pool)
	putOutboxIssue(t, pool, records, record.Issue{Key: root.Key, Tree: root.Key, Project: root.Project, Repo: root.ResolvedRepo,
		Title: root.Title, DefaultBranch: "main", GitHubRepo: root.ResolvedRepo, Phase: phase.Admitted,
		OwnState: record.IssueAdmitted, Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: root.Rank,
		LastDispatchSeq: before.LastSeq, HandedOver: true, ReadmittedGeneration: 2, ReadmittedSeq: before.LastSeq})
	ref := dispatch.DocumentRef(root.Key, true, "")
	state, decision := "approved", record.DecisionDesignApproved
	if priorApproval {
		old, err := r.client.Approval(t.Context(), root.PrimaryArtifactID)
		if err != nil || old.Version == nil || old.At.IsZero() {
			t.Fatalf("read the person's original approval: %+v, %v", old, err)
		}
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: root.Key, Ref: ref, Decision: record.DecisionDesignApproved,
				Actor: old.By.Name(), At: old.At, Seq: old.Seq, Artifact: root.PrimaryArtifactID, Version: *old.Version})
		}); err != nil {
			t.Fatalf("keep the standing approval while the root waits: %v", err)
		}
		state, decision = "changes_requested", record.DecisionDesignChangesRequested
		dispatchCallAs(t, r.board.base, http.MethodPost, "/api/v2/artifacts/"+root.PrimaryArtifactID+"/reviews",
			map[string]any{"state": state, "reason": "Identify who checked the records."}, nil, asPerson)
	} else {
		r.approve(t, r.row(t, root.Key))
	}
	shown := r.row(t, root.Key)
	current, err := r.client.Approval(t.Context(), root.PrimaryArtifactID)
	if err != nil || current.State != state || current.Version == nil || current.Seq <= before.LastSeq || current.Seq > shown.LastSeq {
		t.Fatalf("premise: the new review must commit through the checked revision %d: %+v, %v", shown.LastSeq, current, err)
	}
	if local := readIssue(t, pool, root.Key); local.LastDispatchSeq >= current.Seq {
		t.Fatalf("premise: the latest review must still be missing from local intake: %+v", local)
	}
	log := quietLogger()
	engine := workflow.New(records, workflow.Config{Project: root.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, root.Project, log)
	work := &workflowRuntime{pool: pool, records: records, dispatch: r.client, dispatchProject: root.Project,
		engine: engine, admission: admission, log: log, life: t.Context()}
	if err := work.configureTaskWorkflow(config.Config{Project: root.Project}, r.client); err != nil {
		t.Fatal(err)
	}
	admission.UseTaskReader(func(string) {})
	seedFixtureRank(t, pool, root.Project, nil, []string{root.Key}, []string{root.Key})
	tick := func(ctx context.Context) {
		t.Helper()
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatalf("run the admission pass: %v", err)
		}
	}
	ctx := admission.ReadTaskAdmission(t.Context(), []string{root.Key})
	tick(ctx)
	reserved, err := store.ReadOnly(t.Context(), pool, "read the saved slot reservation", records.SlotReservations)
	if err != nil || len(reserved) != 1 || reserved[0].Issue != root.Key || reserved[0].Revision != shown.LastSeq || !reserved[0].MoveToActive {
		t.Fatalf("the queued root was not reserved against the current Dispatch revision: %+v, %v", reserved, err)
	}
	ctx, err = work.readTaskGrantChecks(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if moved := r.row(t, root.Key); moved.Status != "in_progress" || moved.LastSeq <= shown.LastSeq {
		t.Fatalf("Dispatch did not commit the checked promotion from revision %d: %+v", shown.LastSeq, moved)
	}
	tick(ctx)
	starts := textRows(t, pool, `select payload::text from outbox_written where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect'`, root.Key)
	if len(starts) != 1 {
		t.Fatalf("the checked reservation must queue one architect start, got %v", starts)
	}
	var start record.SuperviseRequest
	if err := json.Unmarshal([]byte(starts[0]), &start); err != nil {
		t.Fatal(err)
	}
	if start.Generation != 2 || start.Kept == nil || len(start.Kept.Decisions) != 1 || priorApproval && start.Kept.Approved != 0 {
		t.Fatalf("the readmitted root's first architect must get the one standing review: %+v", start)
	}
	got := start.Kept.Decisions[0]
	if got.Issue != root.Key || got.Decision != decision || got.Seq != current.Seq ||
		!got.At.Equal(current.At) || got.Actor != current.By.Name() || got.Version != *current.Version ||
		got.Ref != ref || got.Artifact != root.PrimaryArtifactID {
		t.Fatalf("the first architect got %+v, want the committed %s at %d", got, state, current.Seq)
	}
	named := fmt.Sprintf("%s (%s by %s)", ref, decision, current.By.Name())
	if !strings.Contains(start.Task, named) {
		t.Fatalf("the architect's task did not name the committed review: %q", start.Task)
	}
}
