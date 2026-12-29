package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The controller writes a child's status in Dispatch under its own session, and Dispatch marks the
// event status_role controller. The task path takes that event: the park keeps the child in
// verifying with its close wait, and the controller's todo resumes the same verification.
func TestNativeControllerStatusParksAndResumesAVerifyingChild(t *testing.T) {
	for _, parked := range []string{"backlog", "icebox"} {
		t.Run(parked, func(t *testing.T) {
			ctx := t.Context()
			const project, root, child = "LEGION", "LEGION-940", "LEGION-941"
			const controller = "0196f1d2-3c4b-7a8e-9f00-000000000941"
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			entered := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
			wait, err := json.Marshal(record.StoredWait{Entered: entered, EnteredGeneration: 1,
				Checks: []record.WaitCheck{{ID: "c-child", When: "merge", Answer: "no result", Since: entered}}})
			if err != nil {
				t.Fatal(err)
			}
			parent := root
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Project: project, Tree: root, Title: "Root",
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1, HandedOver: true,
				Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Implementing, Rank: "U", LastDispatchSeq: 1})
			putOutboxIssue(t, pool, records, record.Issue{Key: child, Project: project, Tree: root, Parent: &parent, Title: "Child",
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Generation: 1, HandedOver: true,
				Status: "testing", DispatchStatus: "testing", Phase: phase.Verifying, Rank: "V", LastDispatchSeq: 10,
				CloseWaitSince: &entered, CloseWait: wait})

			var mu sync.Mutex
			events := map[int64]json.RawMessage{}
			var snapshot dispatch.WorkflowSnapshot
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+child+"/workflow":
					_ = json.NewEncoder(w).Encode(snapshot)
				case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+child+"/events" && req.URL.Query().Get("ids") != "":
					id, err := strconv.ParseInt(req.URL.Query().Get("ids"), 10, 64)
					if err != nil || events[id] == nil {
						t.Errorf("read of an unknown Dispatch event %s", req.URL)
						w.WriteHeader(http.StatusNotFound)
						return
					}
					_ = json.NewEncoder(w).Encode([]json.RawMessage{events[id]})
				case req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues" && req.URL.Query().Get("parent") == child:
					_ = json.NewEncoder(w).Encode([]any{})
				default:
					t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			admission := admit.New(records, engine, 1, project, quietLogger())
			work := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: project, engine: engine,
				log: quietLogger(), now: time.Now}
			queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			queue.lifecycleHandlers = admit.Handlers(records, project, engine, admission)

			// write stores the controller's status event in Dispatch, shows it in the workflow snapshot,
			// and hands the task path the notification the intake consumer builds for it.
			write := func(id, seq int64, status string) {
				t.Helper()
				raw, err := json.Marshal(map[string]any{
					"id": id, "issue_key": child, "project": project, "seq": seq, "type": "issue.updated", "notify": true,
					"created_at": time.Now().UTC(), "actor": map[string]string{"kind": "session", "id": controller},
					"payload": map[string]any{"key": child, "status": status, "title": "Child", "rank": "V", "labels": []string{"legion"},
						"parent": root, "resolved_repo": "acme/widgets", "changed": []string{"status"}, "last_seq": seq,
						"blocked_by": []string{}, "claim": nil, "status_role": "controller"},
				})
				if err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				events[id] = raw
				snapshot = dispatch.WorkflowSnapshot{Issue: child, Project: project, Revision: seq, Status: status, Open: true, Labeled: true,
					Parent: &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}}
				mu.Unlock()
				hint := intake.IssueHint{Issue: child, Revision: seq, Event: id, Kind: "issue.updated", Lifecycle: true}
				if err := queue.reconcile(ctx, hint); err != nil {
					t.Fatalf("the task path refused the controller's %s at revision %d: %v", status, seq, err)
				}
			}
			read := func() record.Issue {
				t.Helper()
				issue, err := store.ReadOnly(ctx, pool, "read the child", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
					return records.Issue(ctx, tx, child)
				})
				if err != nil || issue == nil {
					t.Fatalf("read %s: %+v, %v", child, issue, err)
				}
				return *issue
			}
			keptWait := func(when string, got record.Issue) {
				t.Helper()
				var stored record.StoredWait
				if got.CloseWaitSince == nil || !got.CloseWaitSince.Equal(entered) || json.Unmarshal(got.CloseWait, &stored) != nil ||
					!stored.Entered.Equal(entered) || len(stored.Checks) != 1 || stored.Checks[0].ID != "c-child" {
					t.Fatalf("%s, %s's close wait since %v is %s, want its original entry at %s with c-child", when, child, got.CloseWaitSince, got.CloseWait, entered)
				}
			}

			beforeEnds := endSessionRows(t, work, child)
			write(301, 11, parked)
			got := read()
			if got.Phase != phase.Verifying || got.Status != parked || got.DispatchStatus != parked || got.Generation != 1 {
				t.Fatalf("after the controller's %s, %s stands in %s at status %s (Dispatch %s), generation %d; want verifying at %s, generation 1: "+
					"the controller's park keeps the verification", parked, child, got.Phase, got.Status, got.DispatchStatus, got.Generation, parked)
			}
			if got.StoppedBy != child {
				t.Fatalf("after the controller's %s, %s is stopped by %q, want %q", parked, child, got.StoppedBy, child)
			}
			keptWait("after the park", got)

			parkedRecord := got
			ends := endSessionRows(t, work, child)
			if ends <= beforeEnds {
				t.Fatalf("the original %s did not queue a session end for %s: before %d, after %d", parked, child, beforeEnds, ends)
			}
			effects := func() int {
				t.Helper()
				count, err := store.ReadOnly(ctx, pool, "count the parked child's outbox rows",
					func(ctx context.Context, tx pgx.Tx) (int, error) {
						var count int
						err := tx.QueryRow(ctx, `select count(*) from outbox where issue = $1`, child).Scan(&count)
						return count, err
					})
				if err != nil {
					t.Fatal(err)
				}
				return count
			}
			beforeReplay := effects()
			requireUnchanged := func(when string) {
				t.Helper()
				after := read()
				if after.Generation != parkedRecord.Generation || after.LastDispatchSeq != parkedRecord.LastDispatchSeq ||
					after.Phase != parkedRecord.Phase || after.Status != parked || after.StoppedBy != child ||
					after.StopSeq != parkedRecord.StopSeq || effects() != beforeReplay || endSessionRows(t, work, child) != ends {
					t.Fatalf("%s changed the parked child or repeated an effect: child=%+v outbox=%d end_session=%d", when, after, effects(), endSessionRows(t, work, child))
				}
				keptWait(when, after)
			}
			if err := queue.reconcile(ctx, intake.IssueHint{Issue: child, Revision: 11, Event: 301, Kind: "issue.updated", Lifecycle: true}); err != nil {
				t.Fatalf("redeliver the controller's committed %s event: %v", parked, err)
			}
			requireUnchanged("the same delivered event")
			write(303, 11, parked)
			requireUnchanged("a second event at the same committed sequence")

			write(302, 12, "todo")
			got = read()
			if got.Phase != phase.Verifying || got.Status != workflow.PhaseStatus(phase.Verifying) || got.DispatchStatus != "todo" ||
				got.Generation != 1 || got.NextChange != 0 || got.LastDispatchSeq != 12 {
				t.Fatalf("after the controller's todo, %s stands in %s at status %s (Dispatch %s), generation %d, change %d, sequence %d; "+
					"want its original verification resumed at %s, generation 1, no change, sequence 12",
					child, got.Phase, got.Status, got.DispatchStatus, got.Generation, got.NextChange, got.LastDispatchSeq, workflow.PhaseStatus(phase.Verifying))
			}
			if got.StoppedBy != "" {
				t.Fatalf("after the controller's todo, %s is still stopped by %q", child, got.StoppedBy)
			}
			keptWait("after the resume", got)
		})
	}
}

// The boot listing of the new daemon reads who wrote the status it shows from the issue's event
// log. A park the controller wrote in its own session while the daemon was down keeps the child in
// verifying, as the live event does; the same write with no status_role leaves the workflow.
func TestABootListingTakesTheControllersParkOfAVerifyingChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role string
		want       phase.Phase
	}{
		{name: "the controller's park", role: "controller", want: phase.Verifying},
		{name: "control: an unmarked session's backlog", want: phase.Done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			payload := map[string]any{"key": writeChild, "status": "backlog", "title": writeChild, "external_links": []any{}, "changed": []string{"status"}}
			if tc.role != "" {
				payload["status_role"] = tc.role
			}
			park, err := json.Marshal(map[string]any{"id": 2, "issue_key": writeChild, "seq": 2, "type": "issue.updated", "notify": true,
				"actor": map[string]string{"kind": "session", "id": "0196f1d2-3c4b-7a8e-9f00-000000000871"}, "payload": payload})
			if err != nil {
				t.Fatal(err)
			}
			w, client, _ := writeBoard(t, "backlog", 2, []json.RawMessage{park}, nil)
			verifying := closedWriteChild()
			verifying.Phase, verifying.Status, verifying.DispatchStatus = phase.Verifying, "testing", "testing"
			putOutboxIssue(t, w.pool, w.records, verifying)

			if err := w.reconcile(context.Background()); err != nil {
				t.Fatalf("reconcile: %v", err)
			}

			if got := client.logReads[writeChild]; got != 1 {
				t.Fatalf("the event log of %s was read %d times, want once", writeChild, got)
			}
			child := readIssue(t, w.pool, writeChild)
			if child == nil || child.Phase != tc.want || child.Status != "backlog" || child.LastDispatchSeq != 2 {
				t.Fatalf("after the listing of the backlog at 2, %s = %+v, want %s at backlog, sequence 2", writeChild, child, tc.want)
			}
		})
	}
}
