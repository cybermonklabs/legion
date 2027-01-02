package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
	lateFailProject   = "LEGION"
	lateFailReceipt   = "7ac44e3d-ff55-4eab-918b-336a1ab25c99"
	lateFailHead      = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	lateFailCheck     = "verify-doc"
	lateFailCloseID   = 40
	lateFailCloseSeq  = 7
	lateFailResultID  = 41
	lateFailResultSeq = 8

	lateFailCloseRequest = "ebdda92b-6eba-4bfc-b08e-890681975db9"
=======
	lateFailProject      = "LEGION"
	lateFailReceipt      = "7ac44e3d-ff55-4eab-918b-336a1ab25c99"
	lateFailHead         = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	lateFailCheck        = "verify-doc"
	lateFailCloseID      = 40
	lateFailCloseRequest = "ebdda92b-6eba-4bfc-b08e-890681975db9"
	lateFailCloseSeq     = 7
	lateFailResultID     = 41
	lateFailResultSeq    = 8
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
)

type lateFailEvent struct {
	ID        int64          `json:"id"`
	IssueKey  string         `json:"issue_key"`
	Seq       int64          `json:"seq"`
	Type      string         `json:"type"`
	Notify    bool           `json:"notify"`
	CreatedAt time.Time      `json:"created_at"`
	Actor     dispatch.Actor `json:"actor"`
	Payload   map[string]any `json:"payload"`
}

func lateFailVerifiedClose(key, parent string, at time.Time) lateFailEvent {
	return lateFailEvent{ID: lateFailCloseID, IssueKey: key, Seq: lateFailCloseSeq, Type: "issue.closed", Notify: true, CreatedAt: at,
		Actor: dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)},
		Payload: map[string]any{"key": key, "status": "done", "title": key, "parent": parent, "labels": []string{"legion"}, "closed_at": at,
			"close": map[string]string{"disposition": "verified", "request_id": lateFailCloseRequest}}}
}

func lateFailRecorded(key string, at time.Time) lateFailEvent {
	return lateFailEvent{ID: lateFailResultID, IssueKey: key, Seq: lateFailResultSeq, Type: "result.recorded", Notify: true, CreatedAt: at,
		Actor: dispatch.Actor{Kind: "user", ID: "person"},
		Payload: map[string]any{"issue": key, "check_issue": key, "result_id": lateFailReceipt, "check_block_id": lateFailCheck,
			"verdict": "fail", "commit_sha": lateFailHead}}
}

// lateFailRow is the issue row that agrees with snapshot, as Dispatch serves both from one record.
func lateFailRow(snapshot dispatch.WorkflowSnapshot) map[string]any {
	row := map[string]any{"key": snapshot.Issue, "project": snapshot.Project, "title": snapshot.Issue, "status": snapshot.Status,
		"last_seq": snapshot.Revision, "resolved_repo": "acme/widgets"}
	if snapshot.Labeled {
		row["labels"] = []string{"legion"}
	}
	if snapshot.Parent != nil {
		row["parent"] = snapshot.Parent.Issue
	}
	return row
}

// lateFailRig composes the task worker as configureTaskWorkflow does, over a Dispatch that serves only the
// reads the worker and the closed-child notice delivery make.
type lateFailRig struct {
	t       *testing.T
	pool    *store.Pool
	records record.Store
	client  *dispatch.HTTPClient
	engine  *workflow.Engine
	queue   *taskIssueQueue
}

func newLateFailRig(t *testing.T, issues []record.Issue, snapshots []dispatch.WorkflowSnapshot, events []lateFailEvent) *lateFailRig {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if req.Method == http.MethodGet {
			if key, ok := strings.CutPrefix(req.URL.Path, "/api/v2/issues/"); ok {
				if key, ok = strings.CutSuffix(key, "/workflow"); ok {
					for _, snapshot := range snapshots {
						if snapshot.Issue == key {
							_ = json.NewEncoder(w).Encode(snapshot)
							return
						}
					}
				} else if req.URL.RawQuery == "exclude=artifacts" {
					for _, snapshot := range snapshots {
						if snapshot.Issue == key {
							_ = json.NewEncoder(w).Encode(lateFailRow(snapshot))
							return
						}
					}
				} else if key, ok = strings.CutSuffix(key, "/close"); ok {
					for _, snapshot := range snapshots {
						if snapshot.Issue == key && snapshot.Status == record.DoneStatus {
							_ = json.NewEncoder(w).Encode(map[string]any{"state": "closed", "disposition": "verified",
								"close_sequence": lateFailCloseSeq, "close_request_id": lateFailCloseRequest, "revision": snapshot.Revision})
							return
						}
					}
				}
				if issue, closeRead := strings.CutSuffix(key, "/close"); closeRead && req.URL.RawQuery == "" {
					for _, snapshot := range snapshots {
						if snapshot.Issue == issue && snapshot.Status == "done" &&
							slices.ContainsFunc(events, func(event lateFailEvent) bool {
								return event.IssueKey == issue && event.Type == "issue.closed"
							}) {
							_ = json.NewEncoder(w).Encode(dispatch.CloseState{
								Issue: issue, Revision: snapshot.Revision, State: "closed", Disposition: "verified",
								Request: &dispatch.CloseRecord{Issue: issue, RequestID: lateFailCloseRequest,
									ExpectedRevision: lateFailCloseSeq - 1, Outcome: "closed", Revision: lateFailCloseSeq},
							})
							return
						}
					}
				}
				if req.URL.Query().Get("exclude") == "artifacts" {
					for _, snapshot := range snapshots {
						if snapshot.Issue == key {
							issue := map[string]any{"key": key, "project": snapshot.Project, "title": key,
								"status": snapshot.Status, "last_seq": snapshot.Revision}
							if snapshot.Labeled {
								issue["labels"] = []string{"legion"}
							}
							if snapshot.Parent != nil {
								issue["parent"] = snapshot.Parent.Issue
							}
							_ = json.NewEncoder(w).Encode(issue)
							return
						}
					}
				}
			}
			if key, ok := strings.CutPrefix(req.URL.Path, "/api/v2/issues/"); ok && req.URL.Query().Has("after") {
				if key, ok = strings.CutSuffix(key, "/events"); ok {
					after, err := strconv.ParseInt(req.URL.Query().Get("after"), 10, 64)
					later := slices.DeleteFunc(slices.Clone(events), func(event lateFailEvent) bool {
						return event.IssueKey != key || event.Seq <= after
					})
					if err == nil {
						_ = json.NewEncoder(w).Encode(dispatchtest.Page(req.URL.Query(), later))
						return
					}
				}
			}
			if key, ok := strings.CutPrefix(req.URL.Path, "/api/v2/issues/"); ok && req.URL.Query().Has("ids") {
				if key, ok = strings.CutSuffix(key, "/events"); ok {
					id, err := strconv.ParseInt(req.URL.Query().Get("ids"), 10, 64)
					for _, event := range events {
						if err == nil && event.IssueKey == key && event.ID == id {
							_ = json.NewEncoder(w).Encode(dispatchtest.Page(req.URL.Query(), []lateFailEvent{event}))
							return
						}
					}
				}
			}
			if key, ok := strings.CutPrefix(req.URL.Path, "/api/v1/issues/"); ok &&
				req.URL.RawQuery == fmt.Sprintf("after=%d&limit=200", lateFailCloseSeq) {
				if issue, eventsRead := strings.CutSuffix(key, "/events"); eventsRead {
					page := make([]lateFailEvent, 0, 1)
					for _, event := range events {
						if event.IssueKey == issue && event.Seq > lateFailCloseSeq {
							page = append(page, event)
						}
					}
					if len(page) != 0 {
						_ = json.NewEncoder(w).Encode(page)
						return
					}
				}
			}
		}
		t.Errorf("unexpected Dispatch request %s %s", req.Method, req.URL)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(server.Close)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	for _, issue := range issues {
		putOutboxIssue(t, pool, records, issue)
	}
	client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
	engine := workflow.New(records, workflow.Config{Project: lateFailProject, Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	work := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: lateFailProject, engine: engine,
		log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(work, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.offerClosedChildCheckNotice = work.offerClosedChildCheckNotice
	return &lateFailRig{t: t, pool: pool, records: records, client: client, engine: engine, queue: queue}
}

func (r *lateFailRig) lastRow() int64 {
	r.t.Helper()
	var last int64
	if err := r.pool.QueryRow(r.t.Context(), `select coalesce(max(id), 0) from outbox`).Scan(&last); err != nil {
		r.t.Fatal(err)
	}
	return last
}

// failAfterClose gives the fail recorded after the close to the task worker, as the Dispatch consumer hands
// it over, and then to the engine's door for result facts, where the close wait told the controller.
func (r *lateFailRig) failAfterClose(key string) {
	r.t.Helper()
	ctx := r.t.Context()
	hint := intake.IssueHint{Issue: key, Revision: lateFailResultSeq, Event: lateFailResultID, Kind: "result.recorded"}
	if err := r.queue.reconcile(ctx, hint); err != nil {
		r.t.Fatalf("the task worker could not settle the fail recorded after the close of %s: %v", key, err)
	}
	fact, err := intake.ReadTaskIssueFact(ctx, r.client.IssueEvent, hint)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.engine.Apply(ctx, tx, fact)
		return err
	}); err != nil {
		r.t.Fatalf("the workflow engine could not apply the fail recorded after the close of %s: %v", key, err)
	}
}

func (r *lateFailRig) rowsAfter(id int64) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, kind, issue, payload from outbox where id > $1 and `+notStateRows+` order by id`, id)
	if err != nil {
		r.t.Fatal(err)
	}
	written, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		err := row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
		return out, err
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return written
}

func (r *lateFailRig) refuseControllerCopies(after int64, key string) {
	r.t.Helper()
	for _, row := range r.rowsAfter(after) {
		if row.Kind == record.OutboxKindControllerNotice {
			r.t.Fatalf("the fail recorded after the close of %s queued controller notice row %d %s: the controller is sent no copy and no alert of it",
				key, row.ID, row.Payload)
		}
	}
}

func (r *lateFailRig) keptFailure(key string, at time.Time) {
	r.t.Helper()
	var defects []record.Defect
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		defects, err = r.records.Defects(ctx, tx, key)
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	if !slices.ContainsFunc(defects, func(defect record.Defect) bool {
		return defect.Open() && defect.Kind == record.DefectKindCheck && defect.Result == lateFailReceipt && defect.Check == lateFailCheck &&
			defect.Head == lateFailHead && defect.ReportedAt.Equal(at)
	}) {
		r.t.Fatalf("%s keeps the defects %+v, want the open fail %s at %s for its next authorized start", key, defects, lateFailReceipt, lateFailHead)
	}
}

func (r *lateFailRig) lease(id int64) record.OutboxRow {
	r.t.Helper()
	var leased record.OutboxRow
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		row, claimed, err := r.records.ClaimRow(ctx, tx, id, time.Now(), time.Minute)
		if err == nil && !claimed {
			return fmt.Errorf("outbox row %d was not claimed", id)
		}
		leased = row
		return err
	}); err != nil {
		r.t.Fatalf("lease outbox row %d: %v", id, err)
	}
	return leased
}

func TestAFailAfterAVerifiedCloseReachesOnlyTheParentArchitectThatOwnsItsRemedy(t *testing.T) {
	t.Parallel()
	closedAt := time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)
	recordedAt := closedAt.Add(time.Second)
	reason := fmt.Sprintf("Dispatch recorded failure %s for check %s at commit %s.", lateFailReceipt, lateFailCheck, lateFailHead)

	t.Run("the fail of a closed child goes to its parent's architect alone", func(t *testing.T) {
		const root, parent, child, task = "LEGION-1", "LEGION-2", "LEGION-3", "child-task"
		reason := reason + " If the remedy needs a person's decision, open one Dispatch question on " + parent + " for that person."
		rootKey, parentKey := root, parent
		rig := newLateFailRig(t, []record.Issue{
			{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: lateFailProject, Tree: root,
				Title: "Root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1},
			{Key: parent, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: lateFailProject, Tree: root, Parent: &rootKey,
				Title: "Parent", Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 1},
			{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: lateFailProject, Tree: root, Parent: &parentKey,
				Title: "Child", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", LastDispatchSeq: lateFailCloseSeq},
		}, []dispatch.WorkflowSnapshot{
			{Issue: child, Project: lateFailProject, Revision: lateFailResultSeq, Status: "done", Labeled: true,
				Parent: &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: task},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: "done", IssueRevision: lateFailResultSeq,
					Changed: &dispatch.WorkflowPeopleSource{EventID: lateFailCloseID, Sequence: lateFailCloseSeq, At: closedAt,
						Actor: dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(child)}}}}},
			{Issue: parent, Project: lateFailProject, Revision: 5, Status: "in_progress", Open: true, Labeled: true,
				Plan: &dispatch.WorkflowPlan{ID: "plan-of-" + parent, Tasks: []dispatch.WorkflowTask{{ID: task, Role: "implementer", ChildIssue: child}}},
				Tasks: []dispatch.WorkflowTaskSlot{{ID: task, Key: task, Role: "implementer",
					Child: &dispatch.WorkflowIssueState{Issue: child, Status: "done"}}}},
		}, []lateFailEvent{lateFailVerifiedClose(child, parent, closedAt), lateFailRecorded(child, recordedAt)})

		before := rig.lastRow()
		rig.failAfterClose(child)
		rig.refuseControllerCopies(before, child)
		written := rig.rowsAfter(before)
		want := record.ClosedChildCheckNotice{
			Notice: record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: reason},
			Proof: record.ClosedChildNoticeProof{Parent: parent, ParentTask: task, Tree: root, Generation: 1,
				CloseEvent: lateFailCloseID, CloseSeq: lateFailCloseSeq, ResultEvent: lateFailResultID, ResultSeq: lateFailResultSeq, ResultID: lateFailReceipt},
		}
		if len(written) != 1 || written[0].Kind != record.OutboxKindNotice || written[0].Issue != child {
			t.Fatalf("the fail after the close of %s wrote the outbox rows %+v, want one notice row of %s alone", child, written, child)
		}
		payload, err := record.DecodeOutboxPayload(written[0])
		if got, ok := payload.(record.ClosedChildCheckNotice); err != nil || !ok || !reflect.DeepEqual(got, want) {
			t.Fatalf("the notice row of %s reads %#v (%v), want %#v", child, payload, err, want)
		}
		rig.keptFailure(child, recordedAt)

		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		architectClaim(t, sup, root, supervise.StateWorking)
		architectClaim(t, sup, parent, supervise.StateWorking)
		publisher := &holderPublisher{}
		runner := &outbox{log: quietLogger(), pool: rig.pool, dispatch: rig.client, dispatchProject: lateFailProject, records: rig.records,
			notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint,
			coreNow: time.Now, now: time.Now}
		if err := runner.execute(t.Context(), rig.lease(written[0].ID)); err != nil {
			t.Fatalf("deliver the notice row of %s: %v", child, err)
		}
		_, delivered := publisher.snapshot()
		if len(delivered) != 1 || delivered[0].topic != architectTopic(t, parent) {
			t.Fatalf("the notice of %s was published as %+v, want one publish to the architect of %s, the parent that owns its remedy", child, delivered, parent)
		}
		if told, ok := delivered[0].payload.(record.Notice); !ok || told.Kind != record.ClosedCheckFailedNotice || told.Role != claim.RoleArchitect ||
			told.Reason != reason {
			t.Fatalf("the architect of %s was told %#v, want the %s notice %q", parent, delivered[0].payload, record.ClosedCheckFailedNotice, reason)
		}
		rig.refuseControllerCopies(before, child)
	})

	t.Run("a closed root keeps its failure for its next admission", func(t *testing.T) {
		const root = "LEGION-1"
		rig := newLateFailRig(t, []record.Issue{
			{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: lateFailProject, Tree: root,
				Title: "Root", Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", LastDispatchSeq: lateFailCloseSeq,
				ClosedOnChecksAt: &closedAt},
		}, []dispatch.WorkflowSnapshot{
			{Issue: root, Project: lateFailProject, Revision: lateFailResultSeq, Status: "done", Labeled: true},
		}, []lateFailEvent{lateFailRecorded(root, recordedAt)})

		before := rig.lastRow()
		rig.failAfterClose(root)
		rig.refuseControllerCopies(before, root)
		if written := rig.rowsAfter(before); len(written) != 0 {
			t.Fatalf("the fail after the close of %s wrote %+v, want the defect without delivery", root, written)
		}
		rig.keptFailure(root, recordedAt)
	})
}

func TestClosedRootAskNeedsDispatchRecipientConfirmation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, response, terminalReason string
		status                         int
		unconfirmed, expire            bool
	}{
		{name: "old Dispatch returns success", status: http.StatusCreated, response: `{"id":"message"}`, unconfirmed: true},
		{name: "Dispatch confirms receipt", status: http.StatusCreated, response: `{"id":"message","notify_assignee":true}`},
		{name: "Dispatch has no reachable person", status: http.StatusBadRequest,
			response:       `{"code":"INVALID_MESSAGE","error":"neither the issue assignee nor the project default is reachable"}`,
			terminalReason: "neither the issue assignee nor the project default is reachable"},
		{name: "the unconfirmed receipt expires", status: http.StatusCreated, response: `{"id":"message"}`, unconfirmed: true, expire: true,
			terminalReason: "delivery could not be confirmed before the 24-hour Dispatch receipt expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			var elapsed atomic.Int64
			started := time.Now()
			now := func() time.Time { return started.Add(time.Duration(elapsed.Load())) }
			runner, listener := routedOutbox(t, &logs, now)
			root := retroRunningTree()
			putOutboxIssue(t, runner.pool, runner.records, root)
			const defectText = "Dispatch recorded a failed check."
			var defectID int64
			if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				defectID, err = runner.records.PutDefect(ctx, tx, record.Defect{Issue: root.Key, Kind: record.DefectKindCheck,
					Text: defectText, Check: "verify", Result: "failed-result", ReportedAt: now()})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			type send struct {
				Path, Key string
				Notify    bool
			}
			requests := make(chan send, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var payload struct {
					Notify bool `json:"notify_assignee"`
				}
				if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
					t.Errorf("decode issue message: %v", err)
				}
				key := r.Header.Get("Idempotency-Key")
				requests <- send{Path: r.URL.Path, Key: key, Notify: payload.Notify}
				w.Header().Set("Idempotency-Key", key)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.response)
			}))
			t.Cleanup(server.Close)
			runner.dispatch = dispatch.New(server.URL, api.DaemonAPIVersion(), server.Client().Transport)
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, root.Key,
				record.MessagePost{Body: "Who should repair this check?", AssigneeDelivery: &record.AssigneeMessageDelivery{DefectID: defectID}}, now()))
			id := noticeRowID(t, runner.pool)
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-requests:
				want := send{Path: "/api/v2/issues/" + root.Key + "/messages", Key: messageKey(runner.dispatchProject, id), Notify: true}
				if got != want {
					t.Fatalf("the server received %+v, want %+v", got, want)
				}
			default:
				t.Fatal("the sender never attempted the check repair question")
			}
			if tc.unconfirmed {
				const want = "Dispatch did not confirm delivery to the issue's assignee or project default"
				var lastError string
				var first time.Time
				if err := runner.pool.QueryRow(t.Context(), `select last_error, (payload #>> '{assignee_delivery,first_attempt_at}')::timestamptz
					from outbox where id = $1`, id).Scan(&lastError, &first); err != nil || !strings.Contains(lastError, want) ||
					first.Sub(started).Abs() > time.Microsecond {
					t.Fatalf("a 201 without a recipient confirmation left outbox error %q and first attempt %s (%v), want %q at %s",
						lastError, first, err, want, started)
				}
			}
			if tc.expire {
				elapsed.Store(int64(25 * time.Hour))
				if err := runner.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
				select {
				case <-requests:
					t.Error("the sender retried after the 24-hour receipt expired")
				default:
				}
			}
			if !tc.unconfirmed || tc.expire {
				if rows := outboxRows(t, runner.pool); rows != 0 {
					t.Errorf("the completed write or terminal failure left %d outbox rows, want zero", rows)
				}
			}
			var kept string
			if err := runner.pool.QueryRow(t.Context(), `select text from defects where id = $1`, defectID).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			if tc.terminalReason != "" {
				if !strings.HasPrefix(kept, defectText) || !strings.Contains(kept, tc.terminalReason) {
					t.Errorf("the defect records %q, want the original fact and terminal reason %q", kept, tc.terminalReason)
				}
			} else if kept != defectText {
				t.Errorf("the defect records %q, want only %q", kept, defectText)
			}
			if topics := listener.attemptedTopics(); len(topics) != 0 {
				t.Fatalf("the issue question attempted role deliveries to %v", topics)
			}
		})
	}
}
