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

// interleaving is the daemon's Dispatch client with one act of a person between the status row's
// read of the issue and its write: the race the row's sequence fence exists for. It acts once, so
// the read the row makes after Dispatch refuses the write sees the person's issue, not a third
// state.
type interleaving struct {
	dispatch.Client
	act  func()
	done bool
}

func (*interleaving) ForceStartRequest(context.Context, string, string) (dispatch.ForceStartRequestState, error) {
	panic("unexpected dispatch.Client.ForceStartRequest in interleaving")
}

func (*interleaving) PutForceStartState(context.Context, dispatch.ForceStartResult) error {
	panic("unexpected dispatch.Client.PutForceStartState in interleaving")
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

// IssueEvent reads back through the scratch Dispatch's client the fake wraps, which stores the
// events it publishes.
func (d *interleaving) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.Client.IssueEvent(ctx, key, id)
}

// A daemon deployed over a tree already running finds issues whose Dispatch status is not their
// phase's — a child Legion has been planning for hours that Dispatch still shows `todo` — and its
// boot queues the write that corrects each (dispatch://INFRA-714/spec R4). The write carries the
// sequence of the read the row makes as it runs, and Dispatch moves that sequence on every event,
// its own messages included, so a refusal says only that the read was overtaken: the row reads
// again and writes, and Dispatch ends at the phase's status.
func TestTheBootsStatusWriteLandsOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedPlanningRoot(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	bootQueuesTheWrite(t, pool, issue, engine)

	// A person leaves a comment while the row is between its read and its write; the status is
	// untouched, but Dispatch has moved the issue's sequence on.
	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "any news?"}, nil)
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the boot's status write: %v", err)
	}

	if !client.done {
		t.Fatal("the comment was never made, so nothing overtook the row's read")
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want in_progress: the row read again and wrote", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the write = %d, want the boot's finished", rows)
	}
}

// detailRefusing is a transport that refuses, with an error, every read of issue's detail — any
// GET /api/v1/issues/<issue>, and GET /api/v2/issues/<issue> with any query but exclude=artifacts —
// and counts those reads and the reads of the issue's row, which it sends on through base, as it
// sends every other request.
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

// The boot's status write reads the issue from the real server's read of its row alone, and the
// write Dispatch fences on that read's sequence lands: Dispatch shows the phase's status, with no
// read of the issue's detail made, so the write lands as well on an issue whose detail Dispatch
// cannot answer.
func TestAStatusWriteLandsOnScratchDispatchWithNoDetailRead(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedPlanningRoot(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	bootQueuesTheWrite(t, pool, issue, engine)

	base := &http.Transport{}
	t.Cleanup(base.CloseIdleConnections)
	reads := &detailRefusing{issue: issue, base: base}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, reads)),
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the boot's status write: %v", err)
	}

	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want in_progress: the status row read the issue's row and wrote", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the write = %d, want the boot's finished", rows)
	}
	if rows, details := reads.rows.Load(), reads.details.Load(); rows < 1 || details != 0 {
		t.Fatalf("the daemon made %d reads of %s's row and tried %d of its detail, want at least one of its row and none of its detail", rows, issue, details)
	}
}

// The same write must never land over a change Dispatch recorded after the row's read. A person
// who closes the issue in that moment has ended the work, and the status the row carries is of a
// workflow the issue has left: Dispatch keeps the close and the row finishes having written
// nothing (dispatch://INFRA-714/spec R4).
//
// What the row does not do is tell the engine what it read. That read carries no actor, so the
// engine could only take every change it shows for a person's, and two of the daemon's own rows
// are queued precisely because a change was not a person's — a session's own close or park, which
// the re-assert undoes, would end the tree as if a person had. The close reaches the record
// through its own event, with its actor; until that event arrives the record stands where the
// workflow left it, which is what this case reads.
func TestABootStatusWriteDoesNotLandOverACloseScratchDispatchTookAfterItsRead(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedPlanningRoot(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	bootQueuesTheWrite(t, pool, issue, engine)

	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
		setDispatchStatus(t, baseURL, issue, "done")
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the boot's status write: %v", err)
	}

	if got := dispatchStatusOf(t, baseURL, token, issue); got != "done" {
		t.Fatalf("Dispatch shows %s at %q, want the person's done: the daemon wrote nothing over it", issue, got)
	}
	recorded := recordOf(t, pool, records, issue)
	if !workflow.InWorkflow(recorded) {
		t.Fatalf("the record of %s = %+v, want it where the workflow left it: the row's read decides its own write and tells the engine nothing", issue, recorded)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the close = %d, want the boot's finished having written nothing", rows)
	}
}

// A person's move within the workflow is as much a change made after the row's read as a close
// is: the row's first attempt writes only while Dispatch shows the status the row observed, and
// the read it makes after the refusal is held to the same comparison. A person who moves the
// issue to another lifecycle status in that moment keeps it, and the row finishes having written
// nothing (dispatch://INFRA-714/spec A6).
func TestABootStatusWriteDoesNotLandOverAPersonsMoveWithinTheWorkflow(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedPlanningRoot(t, pool, records, issue)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	bootQueuesTheWrite(t, pool, issue, engine)

	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
		setDispatchStatus(t, baseURL, issue, "needs_review")
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the boot's status write: %v", err)
	}

	if got := dispatchStatusOf(t, baseURL, token, issue); got != "needs_review" {
		t.Fatalf("Dispatch shows %s at %q, want the person's needs_review: the daemon wrote nothing over it", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the person's move = %d, want the boot's finished having written nothing", rows)
	}
}

// seedPlanningRoot records key as a tree of its own that the older daemon left planning while
// Dispatch still shows it todo: the state the boot corrects. The tree's lifecycle stands open
// under the workflow, because the boot corrects an issue only while its tree runs, and what says
// a tree runs is that lifecycle rather than a slot (record.TreeRuns): a slot counts one issue at
// work now, and a running tree holds none of its own while its issues wait in the line. A root in
// a phase whose tree never opened is a root waiting for its promotion, carrying the phase a
// hand-over left it, and the correction leaves it alone so that `todo` keeps it in the waiting
// line (correctStatuses). The slot is kept beside the lifecycle: this root is at work, so it
// holds one.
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

// bootQueuesTheWrite applies the daemon's boot and holds it to the one status write it queues for
// issue: in_progress, conditional on the todo the record holds.
func bootQueuesTheWrite(t *testing.T, pool *store.Pool, issue string, engine *workflow.Engine) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), pool, "daemon", "boot", intake.DaemonBooted{}, engine); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}
	var kind, status, observed string
	if err := pool.QueryRow(context.Background(),
		"select kind, payload->>'status', payload->>'observedStatus' from outbox where issue = $1", issue).Scan(&kind, &status, &observed); err != nil {
		t.Fatalf("read the row the boot queued: %v", err)
	}
	if kind != string(record.OutboxKindDispatchStatus) || status != "in_progress" || observed != "todo" {
		t.Fatalf("the boot queued a %s row writing %q over %q, want a status write of in_progress over todo", kind, status, observed)
	}
}

// dispatchStatusOf is the status Dispatch itself shows for key.
func dispatchStatusOf(t *testing.T, baseURL, token, key string) string {
	t.Helper()
	issue, err := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).IssueRow(context.Background(), key)
	if err != nil {
		t.Fatalf("read %s from Dispatch: %v", key, err)
	}
	return issue.Status
}

// recordOf is the daemon's own record of key.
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

// statusRowsOf is how many status writes of issue the outbox still holds.
func statusRowsOf(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(),
		"select count(*) from outbox where kind = 'dispatch_status' and issue = $1", issue).Scan(&rows); err != nil {
		t.Fatalf("count the status rows of %s: %v", issue, err)
	}
	return rows
}
