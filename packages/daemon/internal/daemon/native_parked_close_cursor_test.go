package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestNativeParkedReopenRecoversWithheldCloseAndFailureBeforeAdvancing(t *testing.T) {
	for _, tc := range []struct {
		name           string
		removeLabel    bool
		repairFirst    bool
		repairDelayed  bool
		ordinaryClose  bool
		hideChildEvent bool
		superseded     bool
	}{
		{name: "authenticated parked reopen"},
		{name: "label removal reaches the receiver first", removeLabel: true},
		{name: "system parent repair reaches the receiver before the verified close", repairFirst: true},
		{name: "system parent repair reaches the receiver before an ordinary close", repairFirst: true, ordinaryClose: true},
		{name: "the parent feed hides a private child's event between close and repair", repairFirst: true, hideChildEvent: true},
		{name: "an authorized todo and newer in progress displace a delayed repair", repairFirst: true, ordinaryClose: true, superseded: true},
		{name: "a delayed system repair cannot replace a committed park", repairDelayed: true},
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
			if tc.ordinaryClose {
				closed.Actor = busPerson
				closed.Payload["close"] = map[string]any{"disposition": "ordinary"}
			}
			const receipt, head = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
			failed := r.event(key, "result.recorded", 16, busPerson, map[string]any{
				"issue": key, "check_issue": key, "result_id": receipt, "check_block_id": "verify-doc", "verdict": "fail", "commit_sha": head,
			})
			failed.At = closed.At.Add(time.Second)
			parkedAt := int64(17)
			if tc.hideChildEvent {
				parkedAt++
			}
			hasRepair := tc.repairFirst || tc.repairDelayed
			var repair busEvent
			if hasRepair {
				repair = r.issueUpdated(key, "in_progress", parkedAt)
				repair.Actor = map[string]any{"kind": "system", "id": "parent-status-rule"}
				repair.Payload["changed"] = []string{"status", "closed_at"}
				repair.Payload["closed_at"] = nil
				parkedAt++
			}
			statusAfterRepair := "backlog"
			if tc.superseded {
				statusAfterRepair = "todo"
			}
			parked := r.issueUpdated(key, statusAfterRepair, parkedAt)
			if !hasRepair {
				parked.Payload["changed"] = []string{"status", "closed_at"}
				parked.Payload["closed_at"] = nil
			}
			r.store(closed)
			r.store(failed)
			r.store(parked)
			delivered := parked
			history := []busEvent{closed, failed}
			if hasRepair {
				r.store(repair)
				history = append(history, repair)
			}
			history = append(history, parked)
			if tc.superseded {
				delivered = r.issueUpdated(key, "in_progress", parked.Seq+1)
				r.store(delivered)
				history = append(history, delivered)
			}
			labels := []string{"legion"}
			if tc.removeLabel {
				labels = []string{}
				delivered = r.issueUpdated(key, "backlog", parked.Seq+1)
				delivered.Payload["changed"] = []string{"labels"}
				delivered.Payload["labels"] = labels
				delivered.Payload["legion_label_change"] = "removed"
				r.store(delivered)
				history = append(history, delivered)
			}
			var todo busEvent
			if tc.repairFirst && !tc.superseded {
				todo = r.issueUpdated(key, "todo", delivered.Seq+1)
				r.store(todo)
				history = append(history, todo)
			}
			r.board.show(key, "backlog")
			var visible atomic.Pointer[busEvent]
			visible.Store(&delivered)
			cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
				w.Header().Set("Content-Type", "application/json")
				shown := visible.Load()
				status := shown.Payload["status"].(string)
				if cutoverSnapshot(req, key) {
					_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
						Issue: key, Project: r.cfg.Project, Revision: shown.Seq, Status: status, Open: true, Labeled: !tc.removeLabel,
					})
					return true
				}
				if after := req.URL.Query().Get("after"); req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+key+"/events" && after != "" {
					revision, err := strconv.ParseInt(after, 10, 64)
					if err != nil {
						t.Errorf("invalid event page cursor %q: %v", after, err)
						w.WriteHeader(http.StatusBadRequest)
						return true
					}
					page := make([]json.RawMessage, 0, len(history))
					for _, event := range history {
						if event.Seq > revision && event.Seq <= shown.Seq {
							page = append(page, event.raw())
						}
					}
					if tc.hideChildEvent {
						w.Header().Set("Dispatch-Issue-History", strconv.FormatInt(shown.Seq, 10))
					}
					_ = json.NewEncoder(w).Encode(page)
					return true
				}
				if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+key {
					_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "project": r.cfg.Project, "status": status,
						"last_seq": shown.Seq, "labels": labels, "parent": nil, "children": []any{}})
					return true
				}
				return false
			})
			client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
			engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			engine.UseTaskSynchronize()
			admission := admit.New(r.records, engine, 1, r.cfg.Project, quietLogger())
			work := &workflowRuntime{pool: r.st.Pool(), bootStore: r.st, dispatch: client, dispatchProject: r.cfg.Project, records: r.records,
				engine: engine, log: quietLogger(), now: time.Now}
			var applied int
			queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error {
				applied++
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			queue.lifecycleHandlers = admit.Handlers(r.records, r.cfg.Project, engine, admission)
			if tc.superseded {
				hint := intake.IssueHint{Issue: key, Revision: repair.Seq, Event: repair.ID, Kind: repair.Type, Lifecycle: true}
				if err := queue.reconcile(t.Context(), hint); err != nil {
					t.Fatal(err)
				}
				local := r.recorded(key)
				var processed int
				if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events
					where source = 'dispatch' and event_id in ($1, $2)`,
					intake.DispatchEventID(closed.ID), intake.DispatchEventID(repair.ID)).Scan(&processed); err != nil {
					t.Fatal(err)
				}
				if local.Phase != phase.Verifying || local.LastDispatchSeq != root.LastDispatchSeq ||
					local.Generation != root.Generation || processed != 0 || applied != 0 {
					t.Fatalf("superseded repair changed the issue or spent its receipts: issue=%+v, receipts=%d, applies=%d", local, processed, applied)
				}
				return
			}
			if tc.repairFirst {
				visible.Store(&repair)
				hint := intake.IssueHint{Issue: key, Revision: repair.Seq, Event: repair.ID, Kind: repair.Type, Lifecycle: true}
				if err := queue.reconcile(t.Context(), hint); err != nil {
					t.Fatalf("the repair did not recover the close before observing its status: %v", err)
				}
				local := r.recorded(key)
				for _, id := range []int64{closed.ID, repair.ID} {
					var recorded bool
					if err := r.st.Pool().QueryRow(t.Context(), `select exists (
						select 1 from processed_events where source = 'dispatch' and event_id = $1
					)`, intake.DispatchEventID(id)).Scan(&recorded); err != nil || !recorded {
						t.Fatalf("event %d did not retain its own receipt: %v", id, err)
					}
				}
				wantSeq := closed.Seq
				rightClose := local.ClosedOnChecksAt != nil && local.ClosedOnChecksAt.Equal(closed.At)
				if tc.ordinaryClose {
					wantSeq = repair.Seq
					rightClose = local.ClosedOnChecksAt == nil
				}
				if local.Phase != phase.Done || local.Status != "done" || local.DispatchStatus != "in_progress" ||
					local.LastDispatchSeq != wantSeq || !rightClose || local.Generation != root.Generation || applied != 0 {
					t.Fatalf("repair overtook the close or applied a runnable snapshot: local=%+v, applied=%d", local, applied)
				}
				late := intake.IssueHint{Issue: key, Revision: closed.Seq, Event: closed.ID, Kind: closed.Type}
				if err := queue.reconcile(t.Context(), late); err != nil {
					t.Fatalf("deliver the close while Dispatch shows the repair: %v", err)
				}
				local = r.recorded(key)
				if local.LastDispatchSeq != wantSeq || local.DispatchStatus != "in_progress" || local.Generation != root.Generation {
					t.Fatalf("the late close replaced the repair or its verified checkpoint: %+v", local)
				}
				if tc.ordinaryClose {
					return
				}
				visible.Store(&delivered)
			}
			hint := intake.IssueHint{Issue: key, Revision: delivered.Seq, Event: delivered.ID, Kind: delivered.Type, Lifecycle: true}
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
			if tc.repairDelayed {
				hint := intake.IssueHint{Issue: key, Revision: repair.Seq, Event: repair.ID, Kind: repair.Type, Lifecycle: true}
				change, fact, err := intake.ReadTaskIssueLifecycle(t.Context(), client.IssueEvent, hint)
				if err != nil || !change.ParentStatusRepair {
					t.Fatalf("read the delayed repair: %+v, %v", change, err)
				}
				if err := work.applyParentStatusRepair(t.Context(), repair.ID, fact); err != nil {
					t.Fatal(err)
				}
				after := r.recorded(key)
				if after.DispatchStatus != local.DispatchStatus || after.LastDispatchSeq != closed.Seq || after.Generation != root.Generation {
					t.Fatalf("the delayed repair replaced the parked issue's observation: before=%+v after=%+v", local, after)
				}
			}
			if tc.repairFirst {
				visible.Store(&todo)
				hint := intake.IssueHint{Issue: key, Revision: todo.Seq, Event: todo.ID, Kind: todo.Type, Lifecycle: true}
				if err := queue.reconcile(t.Context(), hint); err != nil {
					t.Fatalf("the authorized todo after repair did not settle: %v", err)
				}
				after := r.recorded(key)
				if after.Generation != root.Generation+1 || after.LastDispatchSeq != todo.Seq {
					t.Fatalf("the authorized todo left %+v, want generation %d from revision %d", after, root.Generation+1, todo.Seq)
				}
			}
		})
	}
}
