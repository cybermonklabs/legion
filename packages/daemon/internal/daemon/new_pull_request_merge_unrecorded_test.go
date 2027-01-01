package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// A pull request opened after the upgrade has no pull_requests row: the GitHub intake consumer
// that wrote one was deleted (4e533335). Dispatch records the pull request and its merge, and its
// pull_request.finalized makes the daemon read the workflow snapshot again. That snapshot is enough
// to ask the issue's verified close. It does not record the merge as the run's delivery:
// flow_runs.delivered_at has one writer, workflow.Engine.deliveryOfRun, reached only through
// Engine.TakeMerge, which the workflow core calls only for a pull request whose row is merged.
func TestANewPullRequestsMergeIsRecordedAsTheRunsDelivery(t *testing.T) {
	t.Parallel()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool := st.Pool()
	records := record.NewStore()
	const key = "LEGION-7"
	snapshot := deliveredSnapshot(key, nil)
	pull := snapshot.PullRequests[0]
	admitted := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
		Project: "LEGION", Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", HandedOver: true, Rank: "U"}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, admitted); err != nil {
			return err
		}
		return records.OpenFlowRun(ctx, tx, admitted, time.Now().UTC().Add(-time.Hour), "admission", false)
	}); err != nil {
		t.Fatalf("admit %s and open its flow run as admission does: %v", key, err)
	}
	var run int64
	if err := pool.QueryRow(context.Background(), `select id from flow_runs where project = $1 and issue = $2 and ended_at is null`,
		admitted.Project, key).Scan(&run); err != nil {
		t.Fatalf("premise: %s has no open flow run to deliver: %v", key, err)
	}

	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveQuietHistory(w, r, key, snapshot.Revision) {
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+key+"/workflow" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snapshot)
	}))
	t.Cleanup(s.Close)
	client := dispatch.New(s.URL, 1, s.Client().Transport)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{bootStore: st, pool: pool, records: records, engine: engine, dispatch: client, dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: time.Now, issueReconcileWake: make(chan struct{}, 1)}
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return w.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.prepare = w.prepareTaskWorkflow
	done := make(chan error, 1)
	finalized := intake.IssueHint{Issue: key, Revision: snapshot.Revision, Kind: "pull_request.finalized", Reload: true}
	if !queue.offer(t.Context(), finalized, func(err error) { done <- err }) {
		t.Fatal("the queue refused the finalized pull request's read")
	}
	if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the reconcile of the delivered snapshot",
		"the queue must apply the read pull_request.finalized asks for", done); err != nil {
		t.Fatalf("apply the delivered snapshot of %s: %v", key, err)
	}
	wantsOneCloseRow(t, pool, key, "in_progress")

	var deliveredAt *time.Time
	var deliveryPullRepo *string
	var deliveryPullNumber *int
	if err := pool.QueryRow(context.Background(), `select delivered_at, delivery_pr_repo, delivery_pr_number from flow_runs where id = $1`,
		run).Scan(&deliveredAt, &deliveryPullRepo, &deliveryPullNumber); err != nil {
		t.Fatalf("read flow run %d of %s: %v", run, key, err)
	}
	if deliveredAt == nil {
		t.Fatalf("Dispatch shows %s#%d of %s merged into protected %s and its attempt delivered, and the daemon asked the close, "+
			"but flow run %d records no delivery: no route records the merge of a pull request opened after the upgrade", pull.Repository, pull.Number, key, pull.Base, run)
	}
	if deliveryPullRepo == nil || !strings.EqualFold(*deliveryPullRepo, pull.Repository) || deliveryPullNumber == nil || *deliveryPullNumber != pull.Number {
		t.Fatalf("flow run %d delivered pull request %v#%v, want %s#%d", run, deliveryPullRepo, deliveryPullNumber, pull.Repository, pull.Number)
	}
	replayed := make(chan error, 1)
	if !queue.offer(t.Context(), finalized, func(err error) { replayed <- err }) {
		t.Fatal("the queue refused the replayed pull_request.finalized read")
	}
	if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the reconcile of the replayed snapshot",
		"the queue must apply the replayed read", replayed); err != nil {
		t.Fatalf("apply the replayed snapshot of %s: %v", key, err)
	}
	var again *time.Time
	if err := pool.QueryRow(context.Background(), `select delivered_at from flow_runs where id = $1`, run).Scan(&again); err != nil ||
		again == nil || !again.Equal(*deliveredAt) {
		t.Fatalf("a replayed read moved the delivery of flow run %d from %v to %v: %v", run, deliveredAt, again, err)
	}
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		_, readings, err := records.FlowReadingsTx(ctx, tx, admitted.Project, time.Now().UTC(), nil)
		if err != nil {
			return err
		}
		for _, reading := range readings {
			if reading.Repo == admitted.Repo && reading.Delivered == 1 {
				return nil
			}
		}
		t.Errorf("the flow readings /legion/v1/state serves are %+v, want one delivery for %s", readings, admitted.Repo)
		return nil
	}); err != nil {
		t.Fatalf("read the flow readings: %v", err)
	}
}
