package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
		DispatchStatus: "in_progress", HandedOver: true, Rank: "U", LastDispatchSeq: snapshot.Revision - 1}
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
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/issues/" + key + "/workflow":
			_ = json.NewEncoder(w).Encode(snapshot)
		case "GET /api/v1/issues/" + key + "/events":
			writeStoredMergeFinalization(t, w, r, snapshot)
		default:
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	client := dispatch.New(s.URL, 1, s.Client().Transport)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{bootStore: st, pool: pool, records: records, engine: engine, dispatch: client, dispatchProject: "LEGION",
		projectID: "legion", log: quietLogger(), now: time.Now, issueReconcileWake: make(chan struct{}, 1)}
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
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

func TestAPullRequestMergedWhileTheDaemonWasDownSettlesAfterBoot(t *testing.T) {
	t.Parallel()
	const key, project = "LEGION-7", "LEGION"
	for _, tc := range []struct {
		name      string
		protected bool
	}{
		{name: "protected delivery", protected: true},
		{name: "merge outside the protected base"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			outcome := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
			providerTime := outcome.Add(-20 * time.Minute)
			var reread atomic.Bool
			clock := func() time.Time {
				if reread.Load() {
					return outcome.Add(time.Minute)
				}
				return outcome
			}
			st := openOutboxStore(t, isolatedOutboxPool(t))
			pool, records := st.Pool(), record.NewStore()
			snapshot := deliveredSnapshot(key, func(s *dispatch.WorkflowSnapshot) {
				s.Attempts[0].Delivered = tc.protected
				s.PullRequests[0].Protected = tc.protected
			})
			issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key,
				Project: project, Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", HandedOver: true, Rank: "U", LastDispatchSeq: snapshot.Revision - 1}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := recordtest.WriteIssue(ctx, tx, records, issue); err != nil {
					return err
				}
				return records.OpenFlowRun(ctx, tx, issue, outcome.Add(-time.Hour), "admission", false)
			}); err != nil {
				t.Fatalf("keep the already admitted run from before the restart: %v", err)
			}

			var runID int64
			var before *time.Time
			if err := pool.QueryRow(ctx, `select id, delivered_at from flow_runs where project = $1 and issue = $2 and ended_at is null`,
				project, key).Scan(&runID, &before); err != nil || before != nil {
				t.Fatalf("before the roster read: run %d delivered at %v, want an open run without delivery: %v", runID, before, err)
			}
			pull := struct {
				dispatch.WorkflowPull
				MergedAt *time.Time `json:"merged_at"`
			}{snapshot.PullRequests[0], &providerTime}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch req.Method + " " + req.URL.Path {
				case "GET /api/v1/issues":
					_ = json.NewEncoder(w).Encode([]map[string]any{{"key": key, "status": "in_progress", "labels": []string{"legion"}, "last_seq": snapshot.Revision}})
				case "GET /api/v1/issues/" + key + "/events":
					writeStoredMergeFinalization(t, w, req, snapshot)
				case "GET /api/v2/projects/" + project + "/outside-task-grants":
					_ = json.NewEncoder(w).Encode(map[string][]dispatch.OutsideTaskGrant{"grants": {}})
				case "GET /api/v2/issues/" + key + "/workflow":
					_ = json.NewEncoder(w).Encode(struct {
						dispatch.WorkflowSnapshot
						PullRequests any `json:"pull_requests"`
					}{snapshot, []any{pull}})
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL.RequestURI())
					http.NotFound(w, req)
				}
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Linger: time.Hour, Clock: clock}, quietLogger(), workflowtest.Core)
			w := &workflowRuntime{bootStore: st, pool: pool, records: records, engine: engine, dispatch: client, dispatchProject: project,
				projectID: "legion", log: quietLogger(), now: clock, issueReconcileWake: make(chan struct{}, 1)}
			applied := make(chan error, 2)
			queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, read dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
				if hint.Event != 0 || !hint.Reload {
					t.Errorf("got hint %+v; want roster read without a delivered event", hint)
				}
				err := w.applyTaskSnapshot(ctx, read, client, nil)
				applied <- err
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			queue.prepare = w.prepareTaskWorkflow
			for pass := range 2 {
				reread.Store(pass != 0)
				if err := queue.readRoster(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the merge snapshot from the boot roster", "Dispatch has committed it and sent no live finalized event", applied); err != nil {
					t.Fatal(err)
				}
				var reached *time.Time
				var repository *string
				var number *int
				var deliveredRuns int
				if err := pool.QueryRow(ctx, `select delivered_at, delivery_pr_repo, delivery_pr_number,
					(select count(*) from flow_runs where project = $1 and issue = $2 and delivered_at is not null)
					from flow_runs where project = $1 and issue = $2 and id = $3 and ended_at is null`, project, key, runID).
					Scan(&reached, &repository, &number, &deliveredRuns); err != nil {
					t.Fatal(err)
				}
				if !tc.protected {
					if reached != nil || repository != nil || number != nil || deliveredRuns != 0 || statusRowsOf(t, pool, key) != 0 {
						t.Fatalf("roster pass %d recorded an unprotected merge or requested close", pass+1)
					}
					continue
				}
				if reached == nil || !reached.Equal(outcome) || repository == nil || *repository != pull.Repository ||
					number == nil || *number != pull.Number || deliveredRuns != 1 {
					t.Fatalf("roster pass %d credited %d runs; run %d records %v for %v#%v, want one credit for %s#%d at %s (provider time %s)",
						pass+1, deliveredRuns, runID, reached, repository, number, pull.Repository, pull.Number, outcome, providerTime)
				}
				wantsOneCloseRow(t, pool, key, "in_progress")
			}
		})
	}
}

func writeStoredMergeFinalization(t *testing.T, w http.ResponseWriter, req *http.Request, snapshot dispatch.WorkflowSnapshot) {
	t.Helper()
	last, err := strconv.ParseInt(req.URL.Query().Get("after"), 10, 64)
	if err != nil || last < snapshot.Revision-1 {
		t.Errorf("unexpected event history request %s for the saved revision %d", req.URL.RequestURI(), snapshot.Revision-1)
		http.Error(w, "the fixture only holds the finalization", http.StatusBadRequest)
		return
	}
	events := []json.RawMessage{}
	if last == snapshot.Revision-1 {
		pull := snapshot.PullRequests[0]
		events = append(events, issueEvent(snapshot.Issue, snapshot.Revision, "pull_request.finalized",
			dispatch.Actor{Kind: "system", ID: "pull-request-finalized"}, map[string]any{
				"repository": pull.Repository, "number": pull.Number, "head": pull.Head, "merge": pull.Merge,
				"state": pull.State, "base": pull.Base, "protected": pull.Protected,
			}))
	}
	if err := json.NewEncoder(w).Encode(events); err != nil {
		t.Errorf("write Dispatch event history: %v", err)
	}
}
