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

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
				if after := req.URL.Query().Get("after"); req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+key+"/events" && after != "" {
					if tc.fresh {
						t.Errorf("fresh queued todo made an unnecessary history request: %s", req.URL)
						_ = json.NewEncoder(w).Encode([]json.RawMessage{})
						return true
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
					_ = json.NewEncoder(w).Encode(page)
					return true
				}
				return false
			})
			client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
			engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			admission := admit.New(r.records, engine, 1, r.cfg.Project, quietLogger())
			work := &workflowRuntime{pool: r.st.Pool(), dispatch: client, dispatchProject: r.cfg.Project, records: r.records,
				engine: engine, log: quietLogger(), now: time.Now}
			queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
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

func TestNativeRootReopenStartsOneChangeAcrossEventAndSnapshot(t *testing.T) {
	t.Parallel()
	const (
		key                         = "LEGION-897"
		project                     = "LEGION"
		closeSeq, failSeq, reopenSeq = 15, 16, 17
		snapshotSeq                 = 18
		check                       = "verify-doc"
		result                      = "7ac44e3d-ff55-4eab-918b-336a1ab25c99"
		mergeCommit                 = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
		spec                        = "4851edba-2908-4a89-828c-f79ee1a7e434"
		approvedVersion             = 7
	)
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	live := nativeLifecycleHint(key, reopenSeq)
	reload := intake.IssueHint{Issue: key, Revision: snapshotSeq, Reload: true}
	for _, author := range []struct {
		name       string
		actor      dispatch.Actor
		statusRole string
		requester  claim.Role
		person     string
	}{
		{name: "person", actor: person, requester: record.RequesterPerson, person: person.ID},
		{name: "controller", actor: dispatch.Actor{Kind: "session", ID: "registered-controller"},
			statusRole: "controller", requester: claim.RoleController},
	} {
		for _, order := range []struct {
			name          string
			first, replay intake.IssueHint
		}{
			{name: "event then snapshot", first: live, replay: reload},
			{name: "snapshot then event", first: reload, replay: live},
		} {
			t.Run(author.name+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				closedAt := time.Date(2026, 10, 23, 17, 0, closeSeq, 0, time.UTC)
				approval := record.EventMark{Seq: 12, At: closedAt.Add(-3 * time.Second)}
				merge := record.Merge{Number: 12, Repo: "acme/widgets", Base: "main", SHA: mergeCommit, MergedAt: closedAt.Add(-time.Minute)}
				closed := record.Issue{Key: key, Tree: key, Project: project, Title: key, Rank: "A", HandedOver: true,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Phase: phase.Done, Status: record.DoneStatus, DispatchStatus: record.DoneStatus,
					Generation: 3, LastDispatchSeq: closeSeq, ClosedOnChecksAt: &closedAt}
				putOutboxIssue(t, pool, records, closed)
				seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
					if _, err := records.PutMergeSnapshot(ctx, tx, key, merge); err != nil {
						return err
					}
					return records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec,
						ArtifactID: spec, LatestVersion: approvedVersion, ApprovedVersion: new(approvedVersion),
						ApprovedMark: approval, EverOpened: true})
				})

				snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: project, Revision: snapshotSeq, Status: "todo", Open: true, Labeled: true}
				board := &perIssueBoard{
					nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{
						1000 + closeSeq: issueEvent(key, closeSeq, "issue.closed",
							dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(project)}, map[string]any{
								"key": key, "status": record.DoneStatus, "closed_at": closedAt,
								"close": map[string]any{"disposition": "verified", "request_id": "ebdda92b-6eba-4bfc-b08e-890681975db9"},
							}),
						1000 + failSeq: issueEvent(key, failSeq, "result.recorded", person, map[string]any{
							"issue": key, "check_issue": key, "result_id": result, "check_block_id": check, "verdict": "fail", "commit_sha": mergeCommit,
						}),
						live.Event: nativeStatusMove(key, reopenSeq, author.actor, "todo", map[string]any{
							"changed": []string{"status", "closed_at"}, "closed_at": nil, "status_role": author.statusRole,
						}),
						1000 + snapshotSeq: nativeStatusMove(key, snapshotSeq, person, "todo", map[string]any{
							"changed": []string{"title"}, "title": "Updated root title",
						}),
					}},
					snapshots: map[string]*dispatch.WorkflowSnapshot{key: &snapshot},
				}
				engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
				admission := admit.New(records, engine, 1, project, quietLogger())
				work := &workflowRuntime{pool: pool, records: records, engine: engine, dispatch: board,
					dispatchProject: project, log: quietLogger(), now: time.Now}
				queue, err := newTaskIssueQueue(work, perIssueSnapshots{board: board},
					func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error { return nil })
				if err != nil {
					t.Fatal(err)
				}
				queue.lifecycleHandlers = admit.Handlers(records, project, engine, admission)
				for _, hint := range []intake.IssueHint{order.first, order.replay} {
					if err := queue.reconcile(ctx, hint); err != nil {
						t.Fatalf("reconcile %s at %d (reload=%t): %v", key, hint.Revision, hint.Reload, err)
					}
					got := readIssue(t, pool, key)
					const nextGeneration = 4
					if got == nil || got.Generation != nextGeneration || got.NextChange != nextGeneration || got.NextChanges != 1 ||
						got.ReadmittedGeneration != nextGeneration || got.ReadmittedSeq != reopenSeq || got.TodoMoveSeq != reopenSeq ||
						got.Status != "todo" || got.Parent != nil || got.Tree != key ||
						got.NextChangeFollows != merge.Number || got.NextChangeFollowsRepo != merge.Repo {
						t.Fatalf("root after hint %+v = %+v, want one change at generation %d for the todo at %d", hint, got, nextGeneration, reopenSeq)
					}
					defects, err := store.ReadOnly(ctx, pool, "read the root's carried work", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
						return records.Defects(ctx, tx, key)
					})
					if err != nil {
						t.Fatal(err)
					}
					if len(defects) != 2 || !slices.ContainsFunc(defects, func(d record.Defect) bool {
						return d.Kind == record.DefectKindRequest && d.Open() && d.Role == author.requester && d.Person == author.person &&
							d.Generation == closed.Generation && d.CarriedBy == nextGeneration && strings.Contains(d.Text, "Dispatch sequence 17")
					}) || !slices.ContainsFunc(defects, func(d record.Defect) bool {
						return d.Kind == record.DefectKindCheck && d.Open() && d.Result == result && d.Check == check && d.Head == mergeCommit &&
							d.Generation == closed.Generation && d.CarriedBy == nextGeneration
					}) {
						t.Fatalf("root work after hint %+v = %+v, want one %s request and result %s carried by generation %d",
							hint, defects, author.requester, result, nextGeneration)
					}
					gates, err := store.ReadOnly(ctx, pool, "read the root's prior approval", func(ctx context.Context, tx pgx.Tx) (map[record.DesignStep]record.DesignGate, error) {
						return records.GatesOf(ctx, tx, key)
					})
					if err != nil {
						t.Fatal(err)
					}
					gate := gates[record.DesignStepSpec]
					if gate.ArtifactID != spec || gate.ApprovedVersion == nil || *gate.ApprovedVersion != approvedVersion ||
						gate.ApprovedMark.Seq != approval.Seq || !gate.ApprovedMark.At.Equal(approval.At) {
						t.Fatalf("spec gate after hint %+v = %+v, want %s version %d approved at %d", hint, gate, spec, approvedVersion, approval.Seq)
					}
				}
			})
		}
	}
}
