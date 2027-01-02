package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch/dispatchtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestNativeParkedReopenRecoversWithheldCloseAndFailureBeforeAdvancing(t *testing.T) {
	for _, tc := range []struct {
		name        string
		removeLabel bool
		legacyFold  bool
	}{
		{name: "authenticated parked reopen"},
		{name: "label removal reaches the receiver first", removeLabel: true},
		{name: "a stop-only snapshot after the verified close", legacyFold: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBusRig(t)
			key := r.key(1)
			root := r.rootAt(key, phase.Verifying)
			root.LastDispatchSeq = 14
			r.seedRoot(root)

			closed := r.issueUpdated(key, "done", 15)
			closed.Type = "issue.closed"
			closed.Actor = map[string]any{"kind": "session", "id": dispatch.DaemonSession(r.cfg.Project)}
			closed.Payload["closed_at"] = closed.At
			closed.Payload["close"] = map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"}
			const receipt, head = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
			failed := r.event(key, "result.recorded", 16, busPerson, map[string]any{
				"issue": key, "check_issue": key, "result_id": receipt, "check_block_id": "verify-doc", "verdict": "fail", "commit_sha": head,
			})
			failed.At = closed.At.Add(time.Second)
			parked := r.issueUpdated(key, "backlog", 17)
			parked.Payload["changed"] = []string{"status", "closed_at"}
			parked.Payload["closed_at"] = nil
			r.store(closed)
			r.store(failed)
			r.store(parked)
			delivered := parked
			history := []busEvent{closed, failed, parked}
			labels := []string{"legion"}
			if tc.removeLabel {
				labels = []string{}
				delivered = r.issueUpdated(key, "backlog", 18)
				delivered.Payload["changed"] = []string{"labels"}
				delivered.Payload["labels"] = labels
				delivered.Payload["legion_label_change"] = "removed"
				r.store(delivered)
				history = append(history, delivered)
			}
			r.board.show(key, "backlog")
			cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
				w.Header().Set("Content-Type", "application/json")
				if cutoverSnapshot(req, key) {
					snapshot := dispatch.WorkflowSnapshot{
						Issue: key, Project: r.cfg.Project, Revision: delivered.Seq, Status: "backlog", Open: true, Labeled: !tc.removeLabel,
					}
					if tc.legacyFold {
						hold := &report.TaskLifecycleEvent{ID: parked.ID, Seq: parked.Seq, By: key, BySeq: parked.Seq, Labeled: true,
							Status: "backlog", Cause: "backlog", Actor: report.TaskLifecycleActor{Kind: "user", ID: "smoke"}}
						snapshot.Lifecycle = &report.TaskLifecycle{Last: hold, Holding: hold, HoldSeq: hold.Seq, CloseSeq: closed.Seq}
					}
					_ = json.NewEncoder(w).Encode(snapshot)
					return true
				}
				if after := req.URL.Query().Get("after"); req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+key+"/events" && after != "" {
					revision, err := strconv.ParseInt(after, 10, 64)
					if err != nil {
						t.Errorf("invalid event page cursor %q: %v", after, err)
						w.WriteHeader(http.StatusBadRequest)
						return true
					}
					page := make([]json.RawMessage, 0, len(history))
					for _, event := range history {
						if event.Seq > revision {
							page = append(page, event.raw())
						}
					}
					_ = json.NewEncoder(w).Encode(dispatchtest.Page(req.URL.Query(), page))
					return true
				}
				if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+key {
					_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "project": r.cfg.Project, "status": "backlog",
						"last_seq": delivered.Seq, "labels": labels, "parent": nil, "children": []any{}})
					return true
				}
				return false
			})
			client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
			engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			admission := admit.New(r.records, engine, 1, r.cfg.Project, quietLogger())
			work := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, records: r.records,
				engine: engine, log: quietLogger(), now: time.Now}
			queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			queue.lifecycleHandlers = admit.Handlers(r.records, r.cfg.Project, engine, admission)
			hint := intake.IssueHint{Issue: key, Revision: delivered.Seq, Event: delivered.ID, Kind: delivered.Type, Lifecycle: true}
			if tc.legacyFold {
				hint = intake.IssueHint{Issue: key, Reload: true}
			}
			if err := queue.reconcile(t.Context(), hint); err != nil {
				t.Fatalf("the exact native lifecycle event could not settle: %v", err)
			}
			local := r.recorded(key)
			var stoppedBy string
			if err := r.st.Pool().QueryRow(t.Context(), `select stopped_by from issues where key = $1`, key).Scan(&stoppedBy); err != nil || stoppedBy != key {
				t.Fatalf("authenticated stop named source %q, want %q: %v", stoppedBy, key, err)
			}
			var defects []record.Defect
			r.seed("read the late receipt", func(ctx context.Context, tx pgx.Tx) error {
				var err error
				defects, err = r.records.Defects(ctx, tx, key)
				return err
			})
			if local.ClosedOnChecksAt == nil || !local.ClosedOnChecksAt.Equal(closed.At) || local.Status != "done" || local.LastDispatchSeq != 15 ||
				!slices.ContainsFunc(defects, func(defect record.Defect) bool {
					return defect.Open() && defect.Result == receipt && defect.Check == "verify-doc" && defect.Head == head
				}) {
				t.Fatalf("the stop overtook the withheld verified close and exact failure: local=%+v defects=%+v", local, defects)
			}
		})
	}
}
