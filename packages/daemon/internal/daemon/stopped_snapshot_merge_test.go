package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// stoppedMergeRows counts what a read of an issue's snapshot could write to start work on it (its
// claims, supervise starts, task take requests and task launches) and its open and delivered runs.
type stoppedMergeRows struct{ claims, starts, takes, launches, openRuns, deliveredRuns int }

func readStoppedMergeRows(t *testing.T, pool *store.Pool, key string) stoppedMergeRows {
	t.Helper()
	var rows stoppedMergeRows
	if err := pool.QueryRow(context.Background(), `select
		(select count(*) from claims where issue = $1),
		(select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'),
		(select count(*) from task_take_requests where issue = $1),
		(select count(*) from task_agent_launches where issue = $1),
		(select count(*) from flow_runs where issue = $1 and ended_at is null),
		(select count(*) from flow_runs where issue = $1 and delivered_at is not null)`, key).
		Scan(&rows.claims, &rows.starts, &rows.takes, &rows.launches, &rows.openRuns, &rows.deliveredRuns); err != nil {
		t.Fatalf("count the claims, starts, launches and runs of %s: %v", key, err)
	}
	return rows
}

// serveQuietHistory answers Dispatch's page of key's events after a cursor with one comment at each
// later revision through revision, a history that holds no stop. The issue worker reads it before it
// applies a snapshot past the revision it records (recoverMissedTaskStop).
func serveQuietHistory(w http.ResponseWriter, r *http.Request, key string, revision int64) bool {
	if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/"+key+"/events" {
		return false
	}
	after, err := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	page := []map[string]any{}
	for seq := after + 1; seq <= revision; seq++ {
		page = append(page, map[string]any{"id": seq, "issue_key": key, "seq": seq, "type": "comment.created"})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
	return true
}

// readDeliveredSnapshotOf has the task queue read Dispatch's snapshot of key as edit leaves it: by
// default, its attempt delivered, its pull request merged into protected main and its check passed.
// It is the read a pull_request.finalized asks for.
func readDeliveredSnapshotOf(t *testing.T, st *store.Store, records record.Store, engine *workflow.Engine, key string, edit func(*dispatch.WorkflowSnapshot)) {
	t.Helper()
	snapshot := deliveredSnapshot(key, edit)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
	t.Cleanup(server.Close)
	client := dispatch.New(server.URL, 1, server.Client().Transport)
	w := &workflowRuntime{bootStore: st, pool: st.Pool(), records: records, engine: engine, dispatch: client, dispatchProject: "LEGION",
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
		t.Fatalf("the queue refused the read of %s's delivered snapshot", key)
	}
	if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the reconcile of the delivered snapshot",
		"the queue must apply the read pull_request.finalized asks for", done); err != nil {
		t.Fatalf("apply the delivered snapshot of %s at %s: %v", key, snapshot.Status, err)
	}
}

// seedStoppedMergeIssue records key implementing with a flow run that began an hour ago, then, where
// stopped, applies a person's backlog of it through the workflow. It answers Dispatch's status.
func seedStoppedMergeIssue(t *testing.T, pool *store.Pool, records *record.Postgres, engine *workflow.Engine, key string, stopped bool) string {
	t.Helper()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1})
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read the seeded %s (recorded %t): %v", key, issue != nil, err)
		}
		// A resume opens a run without an earlier one; this run began before any read of the merge.
		return records.OpenFlowRun(ctx, tx, *issue, time.Now().UTC().Add(-time.Hour), "resume", false)
	}); err != nil {
		t.Fatalf("open the flow run of %s: %v", key, err)
	}
	if rows := readStoppedMergeRows(t, pool, key); rows.openRuns != 1 || rows.deliveredRuns != 0 {
		t.Fatalf("premise: %s has %+v, want one open run and no delivery", key, rows)
	}
	if !stopped {
		return "in_progress"
	}
	// The issue worker attaches the history read it made of the root's events, which holds no verified
	// close, to a stop of a root that began work (recoverVerifiedCloseBeforeTaskStop).
	applyFact(t, pool, "dispatch", "backlog", intake.DispatchIssue{Key: key, Seq: 2, Type: "issue.updated", Status: "backlog", Title: key,
		Rank: "A", ResolvedRepo: "acme/widgets", HandedOver: true, PersonActor: "smoke", StatusChanged: true, StatusMoveSeq: 2,
		TaskRootHistory: &intake.TaskRootHistoryRead{After: 1, Through: 2}}, engine)
	if got := readIssue(t, pool, key); got.StoppedBy != key || record.InWorkflow(*got) {
		t.Fatalf("premise: the person's backlog left %s stopped by %q, in the workflow %t; want it stopped by itself", key, got.StoppedBy, record.InWorkflow(*got))
	}
	if rows := readStoppedMergeRows(t, pool, key); rows.openRuns != 0 {
		t.Fatalf("premise: the stop of %s left %d open runs; its leave ends the run (workflow leaveSteps)", key, rows.openRuns)
	}
	return "backlog"
}

// TestASnapshotMergeDuringAStopRecordsNoDeliveryAndStartsNoAgent is the Dispatch snapshot route's
// TestAMergeDuringAStopIsRecordedAndStartsNoAgent (workflow), which went with the retired GitHub merge
// consumer. A person's backlog stops the issue (R36: backlog "stops local work in an issue and its
// open descendants"), and the issue's leave ends its flow run (workflow leaveSteps). A run delivery is
// recorded only on an open run (DeliverRunAtMerge reads OpenFlowRunOf), so the snapshot that then shows
// the delivered attempt and its protected merge records no delivery at all. Its read writes no claim,
// start, take or launch of the issue, and the stop stands. The running issue is the control that the
// same read records the delivery, once.
func TestASnapshotMergeDuringAStopRecordsNoDeliveryAndStartsNoAgent(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{true, false} {
		t.Run(map[bool]string{true: "the issue stopped by a person's backlog", false: "control: the issue running"}[stopped], func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-7"
			st := openOutboxStore(t, isolatedOutboxPool(t))
			pool, records := st.Pool(), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			status := seedStoppedMergeIssue(t, pool, records, engine, key, stopped)
			before := readStoppedMergeRows(t, pool, key)
			readDeliveredSnapshotOf(t, st, records, engine, key, func(s *dispatch.WorkflowSnapshot) { s.Status = status })
			after := readStoppedMergeRows(t, pool, key)
			if !stopped {
				if after.deliveredRuns != 1 {
					t.Fatalf("the read of running %s's delivered snapshot left %d delivered runs, want one: the control's premise that the read records a delivery", key, after.deliveredRuns)
				}
				return
			}
			if after.deliveredRuns != 0 || after.openRuns != 0 {
				t.Fatalf("the read of stopped %s's delivered snapshot left %d delivered and %d open runs, want none: the stop ended the run", key, after.deliveredRuns, after.openRuns)
			}
			if after.claims != before.claims || after.starts != before.starts || after.takes != before.takes || after.launches != before.launches {
				t.Fatalf("the read of stopped %s's delivered snapshot wrote work: %+v -> %+v, want no claim, start, take or launch", key, before, after)
			}
			if got := readIssue(t, pool, key); got.StoppedBy != key || record.InWorkflow(*got) {
				t.Fatalf("after the read of its delivered snapshot %s is stopped by %q, in the workflow %t; want the stop kept", key, got.StoppedBy, record.InWorkflow(*got))
			}
		})
	}
}

// TestAnUnrelatedMergeIntoAnotherBranchGivesTheRunNoDelivery is the snapshot route's refusal of the
// unrelated pull request flow_membership_test.go lost with the retired GitHub consumer (#42 on
// unrelated-work there). The snapshot names no head branch: only the base each pull request merged
// into, and whether that base is protected. A merge into an unprotected branch beside the run's own
// makes closesDelivered refuse the whole read, so no pull request of it is credited. The run's own
// merge alone is the control that the same read records the delivery.
func TestAnUnrelatedMergeIntoAnotherBranchGivesTheRunNoDelivery(t *testing.T) {
	t.Parallel()
	for _, unrelated := range []bool{true, false} {
		t.Run(map[bool]string{true: "the run's merge and a merge into unrelated-work", false: "control: the run's merge alone"}[unrelated], func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-7"
			st := openOutboxStore(t, isolatedOutboxPool(t))
			pool, records := st.Pool(), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			seedStoppedMergeIssue(t, pool, records, engine, key, false)
			readDeliveredSnapshotOf(t, st, records, engine, key, func(s *dispatch.WorkflowSnapshot) {
				if unrelated {
					s.PullRequests = append(s.PullRequests, dispatch.WorkflowPull{Repository: "acme/widgets", Number: 43,
						Head: strings.Repeat("c", 40), Merge: strings.Repeat("d", 40), State: "merged", Base: "unrelated-work"})
				}
			})
			want := 1
			if unrelated {
				want = 0
			}
			if rows := readStoppedMergeRows(t, pool, key); rows.deliveredRuns != want {
				t.Fatalf("the read left %s with %d delivered runs, want %d", key, rows.deliveredRuns, want)
			}
		})
	}
}
