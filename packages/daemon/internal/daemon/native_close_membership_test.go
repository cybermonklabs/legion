package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func TestNativeCloseRecoveryUsesPriorAdmissionAndCurrentMembership(t *testing.T) {
	for _, tc := range []struct {
		name         string
		knownClosed  bool
		fresh        bool
		parent       bool
		unlabeled    bool
		stale        bool
		ordinaryEdit string
	}{
		{name: "admitted root with its native close notifications withheld"},
		{name: "fresh queued todo has no prior admission", fresh: true},
		{name: "delayed todo lost its actual parentless membership", knownClosed: true, parent: true},
		{name: "delayed todo lost its current label", knownClosed: true, unlabeled: true},
		{name: "issue row advanced beyond the workflow snapshot", knownClosed: true, stale: true},
		{name: "an ordinary resume still applies after a title edit", ordinaryEdit: "title"},
		{name: "an ordinary root resume does not survive a masked parent edit", ordinaryEdit: "parent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newBusRig(t)
			key := r.key(1)
			root := r.rootAt(key, phase.Admitted)
			root.LastDispatchSeq, root.Status, root.DispatchStatus = 14, "todo", "todo"
			if tc.ordinaryEdit != "" {
				root.Status, root.DispatchStatus = "backlog", "backlog"
			}
			closed := r.issueUpdated(key, "done", 15)
			closed.Type = "issue.closed"
			closed.Actor = map[string]any{"kind": "session", "id": dispatch.DaemonSession(r.cfg.Project)}
			closed.Payload["closed_at"] = closed.At
			closed.Payload["close"] = map[string]any{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"}
			if tc.knownClosed {
				root.LastDispatchSeq, root.Status, root.DispatchStatus = 15, "done", "done"
				root.Phase, root.ClosedOnChecksAt = phase.Done, &closed.At
			}
			r.seedRoot(root)
			if tc.ordinaryEdit != "" {
				if _, err := r.st.Pool().Exec(t.Context(), `update issues set stopped_by = key where key = $1`, key); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.fresh {
				r.seed("the root's prior admission handout", func(ctx context.Context, tx pgx.Tx) error {
					return r.records.StartHandout(ctx, tx, key)
				})
				if got := r.recorded(key).HandoutSeq; got < 14 {
					t.Fatalf("the production handout writer recorded revision %d, want evidence of prior admission", got)
				}
			}
			const receipt = "3ab0fc1f-926a-4b93-a902-d4b04609853d"
			failed := r.event(key, "result.recorded", 16, busPerson, map[string]any{
				"issue": key, "check_issue": key, "result_id": receipt, "check_block_id": "default-doc", "verdict": "fail",
				"commit_sha": "8d393bec13e211a3d9c8d00b5ea2fa543897ebea",
			})
			failed.At = closed.At.Add(time.Second)
			todo := r.issueUpdated(key, "todo", 17)
			todo.Payload["changed"] = []string{"status", "closed_at"}
			todo.Payload["closed_at"] = nil
			history := []busEvent{closed, failed, todo}
			if tc.ordinaryEdit != "" {
				first := r.issueUpdated(key, "backlog", 15)
				first.Payload["changed"] = []string{"title"}
				second := r.issueUpdated(key, "backlog", 16)
				second.Payload["changed"] = []string{"title"}
				todo.Payload["changed"] = []string{"status"}
				edit := r.issueUpdated(key, "todo", 18)
				edit.Payload["changed"] = []string{tc.ordinaryEdit}
				edit.Payload["parent"] = nil
				history = []busEvent{first, second, todo, edit}
			}
			if !tc.fresh {
				for _, event := range history {
					r.store(event)
				}
			}
			r.board.show(key, "todo")
			revision := history[len(history)-1].Seq
			issueRowRevision := revision
			if tc.stale {
				issueRowRevision++
			}
			var parent *string
			if tc.parent {
				parent = new(r.key(2))
			}
			labels := []string{"legion"}
			if tc.unlabeled {
				labels = []string{}
			}
			// The cursors of the history a never-admitted root's todo reads, which holds no stop.
			var freshReads []string
			cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
				w.Header().Set("Content-Type", "application/json")
				if cutoverSnapshot(req, key) {
					_ = json.NewEncoder(w).Encode(dispatch.WorkflowSnapshot{
						Issue: key, Project: r.cfg.Project, Revision: revision, Status: "todo", Open: true, Labeled: true,
					})
					return true
				}
				if req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+key {
					_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "project": r.cfg.Project, "status": "todo",
						"last_seq": issueRowRevision, "labels": labels, "parent": parent, "children": []any{}})
					return true
				}
				if after := req.URL.Query().Get("after"); req.Method == http.MethodGet && req.URL.Path == "/api/v2/issues/"+key+"/events" && after != "" {
					if tc.fresh {
						freshReads = append(freshReads, after)
						return serveQuietHistory(w, req, key, history[len(history)-1].Seq)
					}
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
			hint := intake.IssueHint{Issue: key, Revision: revision, Reload: true}
			if tc.knownClosed || tc.ordinaryEdit != "" {
				hint = intake.IssueHint{Issue: key, Revision: todo.Seq, Kind: todo.Type, Event: todo.ID, Lifecycle: true}
			}
			err = queue.reconcile(t.Context(), hint)
			if tc.stale {
				if err == nil || !strings.Contains(err.Error(), "revision") {
					t.Errorf("mismatched current revision returned %v, want an unavailable revision", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			// The issue worker reads what it has not applied for a stop it missed, before and at the
			// snapshot's revision, and nothing to recover an admission the root never had.
			if tc.fresh && !slices.Equal(freshReads, []string{"14", "16"}) {
				t.Errorf("the fresh queued todo read the history after %q, want only the missed-stop reads after 14 and 16", freshReads)
			}
			local := r.recorded(key)
			if tc.ordinaryEdit != "" {
				var stoppedBy string
				if err := r.st.Pool().QueryRow(t.Context(), `select stopped_by from issues where key = $1`, key).Scan(&stoppedBy); err != nil {
					t.Fatal(err)
				}
				if tc.ordinaryEdit == "title" && (stoppedBy != "" || local.LastDispatchSeq != todo.Seq) {
					t.Fatalf("the ordinary todo at revision %d did not release the stop after the title edit: stop=%q local=%+v", todo.Seq, stoppedBy, local)
				}
				if tc.ordinaryEdit == "parent" && (stoppedBy != key || local.LastDispatchSeq != root.LastDispatchSeq) {
					t.Fatalf("the masked parent change let the ordinary stale todo release the stop: stop=%q local=%+v", stoppedBy, local)
				}
				return
			}
			if tc.parent || tc.unlabeled || tc.stale || tc.fresh {
				if local.LastDispatchSeq != root.LastDispatchSeq || local.Generation != root.Generation || local.Status != root.Status {
					t.Fatalf("the stale or never-admitted root advanced from %+v to %+v", root, local)
				}
				return
			}
			var defects []record.Defect
			r.seed("read the exact result after admission", func(ctx context.Context, tx pgx.Tx) error {
				var err error
				defects, err = r.records.Defects(ctx, tx, key)
				return err
			})
			if local.Generation <= root.Generation || local.ReadmittedSeq != todo.Seq || !slices.ContainsFunc(defects, func(defect record.Defect) bool {
				return defect.Result == receipt && defect.CarriedBy == local.Generation
			}) {
				t.Fatalf("the admitted root did not recover the verified close, result and exact todo: local=%+v defects=%+v", local, defects)
			}
		})
	}
}
