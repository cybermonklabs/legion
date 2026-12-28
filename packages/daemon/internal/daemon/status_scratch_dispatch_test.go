package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type interleaving struct {
	dispatch.Client
	act  func()
	done bool
}

func (d *interleaving) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	issue, err := d.Client.IssueRow(ctx, key)
	if err != nil || d.done {
		return issue, err
	}
	d.done = true
	d.act()
	return issue, err
}

func (d *interleaving) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.Client.IssueEvent(ctx, key, id)
}

func TestTheAdmissionsStatusWriteLandsOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedPlanningRoot(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admissionQueuesTheWrite(t, pool, records, issue)

	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "any news?"}, nil)
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the admission's status write: %v", err)
	}

	if !client.done {
		t.Fatal("the comment was never made, so nothing overtook the row's read")
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want in_progress: the row read again and wrote", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the write = %d, want the admission's finished", rows)
	}
}

type detailRefusing struct {
	issue         string
	base          http.RoundTripper
	rows, details atomic.Int64
}

func (d *detailRefusing) RoundTrip(r *http.Request) (*http.Response, error) {
	if key, row := oneIssueRead(r); key == d.issue {
		if !row {
			d.details.Add(1)
			return nil, fmt.Errorf("the test refuses a read of the detail of %s: GET %s", d.issue, r.URL.RequestURI())
		}
		d.rows.Add(1)
	}
	return d.base.RoundTrip(r)
}

func TestAStatusWriteLandsOnScratchDispatchWithNoDetailRead(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedPlanningRoot(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admissionQueuesTheWrite(t, pool, records, issue)

	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	reads := &detailRefusing{issue: issue, base: base}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, reads)),
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the admission's status write: %v", err)
	}

	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want in_progress: the status row read the issue's row and wrote", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the write = %d, want the admission's finished", rows)
	}
	if rows, details := reads.rows.Load(), reads.details.Load(); rows < 1 || details != 0 {
		t.Fatalf("the daemon made %d reads of %s's row and tried %d of its detail, want at least one of its row and none of its detail", rows, issue, details)
	}
}

func TestAnAdmissionsStatusWriteDoesNotLandOverACloseScratchDispatchTookAfterItsRead(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedPlanningRoot(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admissionQueuesTheWrite(t, pool, records, issue)

	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
		setDispatchStatus(t, baseURL, issue, "done")
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the admission's status write: %v", err)
	}

	if got := dispatchStatusOf(t, baseURL, token, issue); got != "done" {
		t.Fatalf("Dispatch shows %s at %q, want the person's done: the daemon wrote nothing over it", issue, got)
	}
	recorded := recordOf(t, pool, records, issue)
	if !workflow.InWorkflow(recorded) {
		t.Fatalf("the record of %s = %+v, want it where the workflow left it: the row's read decides its own write and tells the engine nothing", issue, recorded)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the close = %d, want the admission's finished having written nothing", rows)
	}
}

func TestAnAdmissionsStatusWriteDoesNotLandOverAPersonsMoveWithinTheWorkflow(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedPlanningRoot(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	admissionQueuesTheWrite(t, pool, records, issue)

	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
		setDispatchStatus(t, baseURL, issue, "needs_review")
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the admission's status write: %v", err)
	}

	if got := dispatchStatusOf(t, baseURL, token, issue); got != "needs_review" {
		t.Fatalf("Dispatch shows %s at %q, want the person's needs_review: the daemon wrote nothing over it", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the person's move = %d, want the admission's finished having written nothing", rows)
	}
}

func seedPlanningRoot(t *testing.T, pool *store.Pool, records record.Store, key string) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: key, Project: "LEGION", Title: key, Phase: phase.Planning, Generation: 1,
			Status: "todo", DispatchStatus: "todo", HandedOver: true, Rank: "U"}, phase.Planning); err != nil {
			return err
		}
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := records.OpenTreeLifecycle(ctx, tx, project, key, treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		return records.PutSlot(context.Background(), tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now()})
	}); err != nil {
		t.Fatalf("seed the planning root: %v", err)
	}
}

// admissionQueuesTheWrite queues the in_progress over todo row that admission queues when it starts
// a todo root (internal/admit/admit.go, R48). Since R47 the boot queues no status repair.
func admissionQueuesTheWrite(t *testing.T, pool *store.Pool, records record.Store, issue string) {
	t.Helper()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now()))
	var kind, status, observed string
	if err := pool.QueryRow(context.Background(),
		"select kind, payload->>'status', payload->>'observedStatus' from outbox where issue = $1", issue).Scan(&kind, &status, &observed); err != nil {
		t.Fatalf("read the row admission queued: %v", err)
	}
	if kind != string(record.OutboxKindDispatchStatus) || status != "in_progress" || observed != "todo" {
		t.Fatalf("admission queued a %s row writing %q over %q, want a status write of in_progress over todo", kind, status, observed)
	}
}

func dispatchStatusOf(t *testing.T, baseURL, token, key string) string {
	t.Helper()
	issue, err := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).IssueRow(context.Background(), key)
	if err != nil {
		t.Fatalf("read %s from Dispatch: %v", key, err)
	}
	return issue.Status
}

func recordOf(t *testing.T, pool *store.Pool, records record.Store, key string) record.Issue {
	t.Helper()
	var issue *record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = records.Issue(context.Background(), tx, key)
		return err
	}); err != nil {
		t.Fatalf("read the record of %s: %v", key, err)
	}
	if issue == nil {
		t.Fatalf("%s is not recorded", key)
	}
	return *issue
}

func statusRowsOf(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(),
		"select count(*) from outbox where kind = 'dispatch_status' and issue = $1", issue).Scan(&rows); err != nil {
		t.Fatalf("count the status rows of %s: %v", issue, err)
	}
	return rows
}
