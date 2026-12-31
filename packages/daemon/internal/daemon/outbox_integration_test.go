package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestOutboxLeaseLetsOnlyOneRunnerExecuteDueRow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), now))
	entered := make(chan struct{})
	release := make(chan struct{})
	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}, entered: entered, release: release}
	first := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	second := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	done := make(chan error, 1)
	go func() { done <- first.RunOnce(context.Background()) }()
	testwait.Receive(t, "the first runner's status write", entered)
	if err := second.RunOnce(context.Background()); err != nil {
		t.Fatalf("second runner: %v", err)
	}
	close(release)
	if err := testwait.Receive(t, "the first runner's run", done); err != nil {
		t.Fatalf("first runner: %v", err)
	}
	if got := client.count(); got != 1 {
		t.Fatalf("status writes = %d, want one leased execution", got)
	}
	if remaining := outboxRows(t, pool); remaining != 0 {
		t.Fatalf("outbox rows = %d, want finished row", remaining)
	}
}

func TestOutboxRetryBacksOffFailedEffect(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), now))
	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}, fail: errors.New("Dispatch down")}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run once: %v", err)
	}
	var attempts int
	var nextAt time.Time
	var lastError string
	if err := pool.QueryRow(context.Background(), "select attempts, next_at, last_error from outbox where "+notStateRows).Scan(&attempts, &nextAt, &lastError); err != nil {
		t.Fatalf("read retried row: %v", err)
	}
	delay := nextAt.Sub(now)
	if attempts != 1 || delay < time.Second-time.Microsecond || delay > time.Second+time.Microsecond || lastError != "set Dispatch issue LEGION-208 to in_progress: Dispatch down" {
		t.Fatalf("retry = attempts=%d delay=%s error=%q", attempts, delay, lastError)
	}
}

func TestOutboxRestartDrainsDueThenExpiredLeaseRows(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	now := clock.Now()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), now))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-209", record.OrdinaryStatusWrite("in_progress", "todo", ""), now))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-210", record.OrdinaryStatusWrite("in_progress", "todo", ""), now.Add(time.Hour)))
	if _, err := pool.Exec(context.Background(), "update outbox set lease_token = 'a-runner-that-died', lease_until = $2 where issue = $1",
		"LEGION-209", now.Add(-time.Second)); err != nil {
		t.Fatalf("leave a lapsed lease on LEGION-209's row: %v", err)
	}

	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}}
	restarted := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, restarted, clock)

	testwait.Eventually(t, "the due row and the lapsed lease's row ran on the boot sweep", func() bool {
		return client.count() == 2 && outboxRows(t, pool) == 1
	})
	testwait.Eventually(t, "the later row's lane armed its wait for the hour", func() bool {
		live, _ := clock.armed(time.Hour)
		return live == 1
	})

	fireSweep(t, clock)
	testwait.Eventually(t, "the sweep ran and the later row's lane looked again", func() bool {
		live, total := clock.armed(time.Hour)
		_, sweeps := clock.armed(outboxLease)
		return live == 1 && total == 2 && sweeps == 2
	})
	if got, remaining := client.count(), outboxRows(t, pool); got != 2 || remaining != 1 {
		t.Fatalf("after the sweep before the hour: writes = %d with %d rows left, want two and the later row", got, remaining)
	}

	clock.advance(time.Hour)
	if fired := clock.fire(time.Hour); fired != 1 {
		t.Fatalf("hour timers fired = %d, want the later row's lane's", fired)
	}
	testwait.Eventually(t, "the later row ran at its hour", func() bool {
		return client.count() == 3 && outboxRows(t, pool) == 0
	})
}

func TestOutboxStaleLeaseFinishLeavesNewLeaseRowUntouched(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), now))

	first := claimDueOutboxRow(t, pool, records, now)
	second := claimDueOutboxRow(t, pool, records, first.LeaseUntil.Add(time.Nanosecond))
	if first.LeaseToken == second.LeaseToken {
		t.Fatal("replacement lease reused the stale token")
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.FinishOutbox(context.Background(), tx, first.ID, first.LeaseToken)
	}); err != nil {
		t.Fatalf("finish stale lease: %v", err)
	}
	if remaining := outboxRows(t, pool); remaining != 1 {
		t.Fatalf("outbox rows after stale finish = %d, want one row under replacement lease", remaining)
	}
}

func claimDueOutboxRow(t *testing.T, pool *store.Pool, records record.Store, now time.Time) record.OutboxRow {
	t.Helper()
	var claimed record.OutboxRow
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		due, err := records.DueRows(context.Background(), tx, "LEGION", "", nil, now)
		if err != nil {
			return err
		}
		if len(due) == 0 {
			return errors.New("no row is due")
		}
		row, ok, err := records.ClaimRow(context.Background(), tx, due[0].ID, now, outboxLease)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("row %d was not claimed", due[0].ID)
		}
		claimed = row
		return nil
	}); err != nil {
		t.Fatalf("claim the due outbox row: %v", err)
	}
	return claimed
}

func mustOutboxRow(t *testing.T, issue string, payload record.OutboxPayload, now time.Time) record.OutboxRow {
	t.Helper()
	row, err := record.NewOutboxRow(issue, payload, now)
	if err != nil {
		t.Fatalf("new outbox row: %v", err)
	}
	return row
}

func enqueueOutbox(t *testing.T, pool *store.Pool, records record.Store, row record.OutboxRow) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error { return records.Enqueue(ctx, tx, row) }); err != nil {
		t.Fatalf("enqueue outbox row: %v", err)
	}
}

var notStateRows = "kind not in ('" + strings.Join(stateKindNames(), "', '") + "')"

func outboxRows(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where "+notStateRows).Scan(&rows); err != nil {
		t.Fatalf("count outbox rows: %v", err)
	}
	return rows
}

func isolatedOutboxPool(t *testing.T) *store.Pool {
	t.Helper()
	testdb.RequireUnderBazel(t)
	pool := store.NewPool(testpg.ClonePool(t, "legion_outbox_test"))
	pool.UseProject(testpg.Project)
	return pool
}

type blockingDispatch struct {
	noArtifacts
	mu      sync.Mutex
	issue   dispatch.Issue
	entered chan struct{}
	release <-chan struct{}
	fail    error
	writes  int
	t       testing.TB
}

func (d *blockingDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *blockingDispatch) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *blockingDispatch) IssueRow(context.Context, string) (dispatch.Issue, error) {
	return d.issue, nil
}
func (d *blockingDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *blockingDispatch) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	d.mu.Lock()
	d.writes++
	entered, release, fail := d.entered, d.release, d.fail
	d.mu.Unlock()
	if entered != nil {
		close(entered)
	}
	if release != nil {
		<-release
	}
	return dispatch.Issue{}, fail
}
func (d *blockingDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return errors.New("blockingDispatch takes no hand-over")
}
func (d *blockingDispatch) ReleaseClaim(context.Context, string) error {
	return errors.New("blockingDispatch releases no claim")
}
func (d *blockingDispatch) PostComment(context.Context, string, string, string) error { return nil }
func (d *blockingDispatch) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	return nil, nil
}
func (d *blockingDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *blockingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "blockingDispatch", key, id)
}
func (d *blockingDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "blockingDispatch", project, id)
}
func (d *blockingDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *blockingDispatch) WebhookAppInstalled(context.Context, string) (bool, error) {
	return true, nil
}
func (d *blockingDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *blockingDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *blockingDispatch) PutGatedSteps(context.Context, string, []string) error {
	return nil
}
func (d *blockingDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}
func (d *blockingDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *blockingDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *blockingDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}
func (d *blockingDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}
func (d *blockingDispatch) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.writes
}

func TestOutboxWritesOneIssuesStatusesInOrderWhenTheOlderFailsFirst(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("retro", "in_progress", ""), now))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("todo", "retro", ""), now))
	board := &boardDispatch{status: "in_progress", failures: 1}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: board, now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("first run: %v", err)
	}
	runner.now = func() time.Time { return now.Add(time.Minute) }
	for range 3 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run: %v", err)
		}
	}
	if board.status != "todo" || outboxRows(t, pool) != 0 {
		t.Fatalf("board = %q with %d rows left, want todo and none", board.status, outboxRows(t, pool))
	}
}

func TestAPermanentlyRefusedStatusWriteDoesNotHoldBackTheIssuesLaterWrites(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	now := time.Now().UTC()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("retro", "in_progress", ""), now))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("todo", "retro", ""), now))
	board := &refusingDispatch{status: "in_progress", refuse: map[string]*dispatch.Error{
		"retro": {Status: 422, Code: "INVALID_STATUS", Message: "retro is not a status of this issue"},
	}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: board, now: func() time.Time { return now }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

	for range 3 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run: %v", err)
		}
		now = now.Add(time.Minute)
		runner.now = func() time.Time { return now }
	}

	var kinds []string
	rows, err := pool.Query(context.Background(), "select kind from outbox where issue = 'LEGION-208' order by id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, kind)
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
	if fmt.Sprint(kinds) != "[notice]" {
		t.Fatalf("outbox holds %v for LEGION-208, want the architect's notice alone: the refused row is finished and the one behind it runs", kinds)
	}
	if board.reads < 2 {
		t.Fatalf("Dispatch was read %d times, want the later write to have run too", board.reads)
	}
}

func TestACredentialOrUncodedRefusalIsRiddenOutRatherThanDroppingTheWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal *dispatch.Error
	}{
		{"a revoked token", &dispatch.Error{Status: 401, Code: "UNAUTHORIZED", Message: "token revoked"}},
		{"a token without the scope", &dispatch.Error{Status: 403, Code: "FORBIDDEN", Message: "forbidden"}},
		{"a refusal Dispatch did not make", &dispatch.Error{Status: 422, Message: "<html>gateway</html>"}},
		{"a parent a concurrent reparent moved at every attempt", &dispatch.Error{Status: 409, Code: dispatch.ParentContended, Message: "LEGION-208's parent changed at each of 2 attempts while this request waited to lock it, so nothing was applied: read the issue and retry"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			now := time.Now().UTC()
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("retro", "in_progress", ""), now))
			board := &refusingDispatch{status: "in_progress", refuse: map[string]*dispatch.Error{"retro": tc.refusal}}
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: board, now: func() time.Time { return now }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run: %v", err)
			}

			if rows := outboxRows(t, pool); rows != 1 {
				t.Fatalf("outbox holds %d rows, want the write still pending", rows)
			}

			delete(board.refuse, "retro")
			now = now.Add(time.Minute)
			runner.now = func() time.Time { return now }
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run after the refusal stops: %v", err)
			}
			if board.status != "retro" || outboxRows(t, pool) != 0 {
				t.Fatalf("board = %q with %d rows left, want retro and none", board.status, outboxRows(t, pool))
			}
		})
	}
}

type refusingDispatch struct {
	noArtifacts
	status string
	reads  int
	refuse map[string]*dispatch.Error
	t      testing.TB
}

func (d *refusingDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *refusingDispatch) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *refusingDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.reads++
	return dispatch.Issue{Key: key, Status: d.status}, nil
}
func (d *refusingDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *refusingDispatch) SetStatusAt(_ context.Context, _ dispatch.Issue, status string) (dispatch.Issue, error) {
	if refusal, refused := d.refuse[status]; refused {
		return dispatch.Issue{}, fmt.Errorf("set Dispatch status %s: %w", status, refusal)
	}
	d.status = status
	return dispatch.Issue{}, nil
}
func (d *refusingDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return errors.New("refusingDispatch takes no hand-over")
}
func (d *refusingDispatch) ReleaseClaim(context.Context, string) error {
	return errors.New("refusingDispatch releases no claim")
}
func (d *refusingDispatch) PostComment(context.Context, string, string, string) error { return nil }
func (d *refusingDispatch) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	return nil, nil
}
func (d *refusingDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *refusingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "refusingDispatch", key, id)
}
func (d *refusingDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "refusingDispatch", project, id)
}
func (d *refusingDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *refusingDispatch) WebhookAppInstalled(context.Context, string) (bool, error) {
	return true, nil
}
func (d *refusingDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *refusingDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *refusingDispatch) PutGatedSteps(context.Context, string, []string) error {
	return nil
}
func (d *refusingDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}
func (d *refusingDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *refusingDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *refusingDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}
func (d *refusingDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

type boardDispatch struct {
	noArtifacts
	status   string
	failures int
	posted   []string
	t        testing.TB
}

func (d *boardDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *boardDispatch) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}
func (d *boardDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key, Status: d.status}, nil
}
func (d *boardDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}
func (d *boardDispatch) SetStatusAt(_ context.Context, _ dispatch.Issue, status string) (dispatch.Issue, error) {
	if d.failures > 0 {
		d.failures--
		return dispatch.Issue{}, errors.New("Dispatch down")
	}
	d.status = status
	return dispatch.Issue{}, nil
}
func (d *boardDispatch) HandOver(context.Context, dispatch.Issue, string) error {
	return errors.New("boardDispatch takes no hand-over")
}
func (d *boardDispatch) ReleaseClaim(context.Context, string) error {
	return errors.New("boardDispatch releases no claim")
}
func (d *boardDispatch) PostComment(_ context.Context, _ string, body, _ string) error {
	d.posted = append(d.posted, body)
	return nil
}
func (d *boardDispatch) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	return nil, nil
}
func (d *boardDispatch) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}
func (d *boardDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "boardDispatch", key, id)
}
func (d *boardDispatch) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "boardDispatch", project, id)
}
func (d *boardDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}
func (d *boardDispatch) WebhookAppInstalled(context.Context, string) (bool, error) { return true, nil }
func (d *boardDispatch) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *boardDispatch) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *boardDispatch) PutGatedSteps(context.Context, string, []string) error { return nil }
func (d *boardDispatch) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}
func (d *boardDispatch) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *boardDispatch) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *boardDispatch) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}
func (d *boardDispatch) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

func TestAPersonsHandoverIsWrittenAfterDispatchRefusesItsFirstWrite(t *testing.T) {
	t.Parallel()
	const dropped = "outbox: a person's handover is not written; the label is gone"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 1, "LEGION", quietLogger())
	for _, tc := range []struct {
		name     string
		key      string
		observed string
		labelled bool
		statuses []string
		logged   int
	}{
		{name: "a person's label on a triage root", key: "LEGION-751", observed: "triage", labelled: true, statuses: []string{"todo"}},
		{name: "a person's approval of a backlog root", key: "LEGION-752", observed: "backlog", labelled: true, statuses: []string{"todo"}},
		{name: "a person's approval of an icebox root", key: "LEGION-753", observed: "icebox", labelled: true, statuses: []string{"todo"}},
		{name: "the label taken off between the queue and the retry", key: "LEGION-754", observed: "triage", logged: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			shown := dispatch.Issue{Key: tc.key, Status: tc.observed, Title: tc.key, Rank: "A", Labels: []string{dispatch.LegionLabel},
				HandedOver: true, ResolvedRepo: "acme/widgets", LastSeq: 4}
			var board outboxDispatch
			if tc.observed != "triage" {
				approved := approvalBoard(tc.key, "the-spec", "the-spec", "operator", false)
				board = approved.outboxDispatch
				shown.PrimaryArtifactID = board.issue.PrimaryArtifactID
			}
			board.issue = shown
			reread := shown
			reread.LastSeq, reread.HandedOver = shown.LastSeq+1, tc.labelled
			if !tc.labelled {
				reread.Labels = nil
			}
			client := &refusedOnceDispatch{outboxDispatch: board, reread: reread}
			var logs bytes.Buffer
			runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", handlers: []intake.Handler{engine, admission},
				log: slog.New(slog.NewJSONHandler(&logs, nil)), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, tc.key, record.PersonHandoverStatusWrite("todo", tc.observed), time.Now()))

			if err := runner.execute(context.Background(), row); err != nil {
				t.Fatalf("execute the person's handover: %v", err)
			}

			if client.refusals != 1 {
				t.Fatalf("Dispatch refused %d writes, want the one interleaved change this test is about", client.refusals)
			}
			if !slices.Equal(client.statuses, tc.statuses) {
				t.Fatalf("status writes = %v, want %v", client.statuses, tc.statuses)
			}
			if len(tc.statuses) > 0 && client.at != reread.LastSeq {
				t.Fatalf("the retry wrote at sequence %d, want the re-read's %d", client.at, reread.LastSeq)
			}
			if notices := controllerNoticesOf(t, pool, tc.key); notices != 0 {
				t.Fatalf("controller notices queued = %d, want none: the retry applies nothing of its read", notices)
			}
			if lines := loggedLines(t, logs.String(), dropped); len(lines) != tc.logged {
				t.Fatalf("logged %q %d times, want %d: %s", dropped, len(lines), tc.logged, logs.String())
			}
		})
	}
}

func TestAPersonsHandoverRetriesARefusedHistoryRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	const key, spec = "LEGION-208", "the-spec"
	now := time.Now().UTC()
	client := approvalBoard(key, spec, spec, "smoke", false)
	client.eventsErr = &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "cannot read issue history"}
	write := record.PersonHandoverStatusWrite("todo", "backlog")
	write.ApprovalSeq = 3
	enqueueOutbox(t, pool, records, mustOutboxRow(t, key, write, now))
	runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: func() time.Time { return now }}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var lastError string
	if err := pool.QueryRow(ctx, `select attempts, last_error from outbox where issue = $1 and kind = $2`,
		key, record.OutboxKindDispatchStatus).Scan(&attempts, &lastError); err != nil {
		t.Fatalf("the handover must remain pending after its history read failed: %v", err)
	}
	if attempts != 1 || !strings.Contains(lastError, "cannot read issue history") ||
		len(client.statuses) != 0 || client.writeKey != "" || outboxRows(t, pool) != 1 {
		t.Fatalf("after the history failure, attempts=%d error=%q writes=%v request key=%q",
			attempts, lastError, client.statuses, client.writeKey)
	}

	client.eventsErr = nil
	now = now.Add(time.Minute)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(client.statuses, []string{"todo"}) || client.writeKey == "" || outboxRows(t, pool) != 0 {
		t.Fatalf("after history recovered, writes=%v request key=%q pending rows=%d",
			client.statuses, client.writeKey, outboxRows(t, pool))
	}
}

func TestAPersonsHandoverDistinguishesIssueReadAndStatusWriteRefusals(t *testing.T) {
	t.Parallel()
	const key, spec = "LEGION-208", "the-spec"
	for _, tc := range []struct {
		name               string
		patchesBeforeRetry int
		lastPatchRead      int64
	}{
		{name: "initial issue read", lastPatchRead: 3},
		{name: "issue reread after conflict", patchesBeforeRetry: 1, lastPatchRead: 4},
		{name: "permanent PATCH refusal", patchesBeforeRetry: 1, lastPatchRead: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			now := time.Now().UTC()
			client := approvalBoard(key, spec, spec, "smoke", false)
			refusal := &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "cannot access the issue"}
			switch tc.name {
			case "initial issue read":
				client.getErr = refusal
			case "issue reread after conflict":
				client.statusApplied = false
				client.statusErr = &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed"}
				reads := 0
				client.issueRead = func() {
					reads++
					if reads == 2 {
						client.issue.LastSeq++
						client.getErr = refusal
					}
				}
			case "permanent PATCH refusal":
				client.statusApplied = false
				client.statusErr = refusal
			}
			write := record.PersonHandoverStatusWrite("todo", "backlog")
			write.ApprovalSeq = 3
			enqueueOutbox(t, pool, records, mustOutboxRow(t, key, write, now))
			runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: func() time.Time { return now }}

			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if len(client.statuses) != tc.patchesBeforeRetry || client.issue.Status != "backlog" {
				t.Fatalf("initial attempt: PATCH calls = %v, issue status = %q", client.statuses, client.issue.Status)
			}
			if tc.patchesBeforeRetry > 0 && client.writeReading != 3 {
				t.Fatalf("the first PATCH read revision %d, want revision 3", client.writeReading)
			}
			if tc.name != "permanent PATCH refusal" {
				var attempts int
				var lastError string
				if err := pool.QueryRow(ctx, `select attempts, last_error from outbox where issue = $1 and kind = $2`,
					key, record.OutboxKindDispatchStatus).Scan(&attempts, &lastError); err != nil || attempts != 1 ||
					!strings.Contains(lastError, refusal.Message) {
					t.Errorf("read refusal must leave one pending retry: attempts=%d error=%q select=%v", attempts, lastError, err)
				}
			}
			client.getErr, client.statusErr, client.issueRead = nil, nil, nil
			client.statusApplied = true
			now = now.Add(time.Minute)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			wantStatus, wantCalls := "todo", tc.patchesBeforeRetry+1
			if tc.name == "permanent PATCH refusal" {
				wantStatus, wantCalls = "backlog", tc.patchesBeforeRetry
			}
			if client.issue.Status != wantStatus || len(client.statuses) != wantCalls {
				t.Fatalf("after recovery: status=%q PATCH calls=%v, want %q with %d calls", client.issue.Status, client.statuses, wantStatus, wantCalls)
			}
			if client.writeReading != tc.lastPatchRead {
				t.Fatalf("the last PATCH read revision %d, want revision %d", client.writeReading, tc.lastPatchRead)
			}
			var pending int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`,
				key, record.OutboxKindDispatchStatus).Scan(&pending); err != nil || pending != 0 {
				t.Fatalf("after settlement, pending status rows=%d error=%v, want none", pending, err)
			}
		})
	}
}

func TestANewerPersonsApprovalCanHandOverAnUnstoppedRoot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	const key, spec = "LEGION-208", "the-spec"
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	client := approvalBoard(key, spec, spec, "first-approver", false)
	initial := client.issue
	initial.Project = "LEGION"
	first := intake.DispatchArtifact{Key: key, ArtifactID: spec, Kind: intake.DispatchArtifactApproved, Version: 1,
		Mark: record.EventMark{Seq: 3, At: time.Now()}, Actor: client.approval.By, Issue: &initial}
	applyFact(t, pool, "dispatch", "first-approval", first, engine)
	if pending := outboxRows(t, pool); pending != 1 {
		t.Fatalf("first approval left %d outbox rows, want one pending handover", pending)
	}
	second := dispatch.Actor{Kind: "user", ID: "latest-approver"}
	current := initial
	current.LastSeq = 4
	client.issue = current
	client.approval.Seq, client.approval.By = 4, second
	newerEvent := issueEvent(key, 4, "artifact.approved", second, map[string]any{"artifact_id": spec, "version": 1, "kind": "person"})
	board := &renewedApprovalDispatch{approvalStatusDispatch: client, newerEvent: newerEvent}
	newer := intake.DispatchArtifact{Key: key, ArtifactID: spec, Kind: intake.DispatchArtifactApproved, Version: 1,
		Mark: record.EventMark{Seq: 4, At: time.Now()}, Actor: second, Issue: &current}
	applyFact(t, pool, "dispatch", "a-newer-approval", newer, engine)
	applyFact(t, pool, "dispatch", "a-newer-approval-redelivered", newer, engine)
	var pending, rowIDs []int64
	if err := pool.QueryRow(ctx, `select array_agg((payload->>'approvalSeq')::bigint order by id), array_agg(id order by id)
		from outbox where issue = $1 and kind = $2`, key, record.OutboxKindDispatchStatus).Scan(&pending, &rowIDs); err != nil {
		t.Fatalf("read queued handovers: %v", err)
	}
	if !slices.Equal(pending, []int64{3, 4}) {
		t.Fatalf("queued approval sequences = %v, want one handover per sequence", pending)
	}
	client.issue.LastSeq = 5
	board.laterEvent = issueEvent(key, 5, "issue.updated", second,
		map[string]any{"key": key, "title": "Updated title", "changed": []string{"title"}})
	runner := &outbox{pool: pool, records: records, dispatch: board, dispatchProject: "LEGION", log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	for range 3 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if client.issue.Status != "todo" || client.issue.LastSeq != 6 || !slices.Equal(client.statuses, []string{"todo"}) {
		t.Fatalf("two valid approvals left issue at %s/%d after PATCH calls %v; want one Todo after the current approval",
			client.issue.Status, client.issue.LastSeq, client.statuses)
	}
	if pending := outboxRows(t, pool); pending != 0 {
		t.Fatalf("after handover, %d outbox rows remain, want none", pending)
	}
	wantOperation := fmt.Sprintf("legion:outbox:%d:5", rowIDs[1])
	if client.writeKey != wantOperation || client.writeReading != 5 {
		t.Errorf("new handover used operation %q at %d, want %q at 5", client.writeKey, client.writeReading, wantOperation)
	}
	var askers []record.OwnWriteAsker
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		askers, err = records.OwnWriteAskersBelow(ctx, tx, key, 7)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(askers) != 1 || askers[0].Requester != record.RequesterPerson || askers[0].Person != second.ID ||
		askers[0].LandedSeq != 6 || askers[0].Operation != wantOperation {
		t.Fatalf("Todo was attributed to %+v; want the landed write in the name of %s", askers, second.ID)
	}
}

func TestAnOlderParkedHandoverKeepsTheCurrentApprovalsAuthority(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	const key, spec, person = "LEGION-208", "the-spec", "latest-approver"
	now := time.Now().UTC()
	client := approvalBoard(key, spec, spec, person, false)
	legacy := record.PersonHandoverStatusWrite("todo", "backlog")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, key, legacy, now))
	current := legacy
	current.ApprovalSeq = 3
	enqueueOutbox(t, pool, records, mustOutboxRow(t, key, current, now.Add(time.Millisecond)))
	runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: func() time.Time { return now.Add(time.Second) }}

	for range 3 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if client.issue.Status != "todo" || !slices.Equal(client.statuses, []string{"todo"}) || client.writeKey == "" {
		t.Fatalf("old and current handovers wrote %v with key %q; want one keyed Todo for the current approval",
			client.statuses, client.writeKey)
	}
	var requester, actor string
	if err := pool.QueryRow(ctx, `select requester, person from own_write_askers where issue = $1 and reading_seq = 3 and landed_seq = 4`, key).
		Scan(&requester, &actor); err != nil || requester != string(record.RequesterPerson) || actor != person {
		t.Fatalf("the landed Todo recorded requester=%q person=%q error=%v, want person %s", requester, actor, err, person)
	}
}

func TestAPersonHandoverReplaysItsStoredUnsuffixedOperation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	const key, spec, person = "LEGION-208", "the-spec", "the-approver"
	now := time.Now().UTC()
	client := approvalBoard(key, spec, spec, person, false)
	payload := record.PersonHandoverStatusWrite("todo", "backlog")
	payload.ApprovalSeq = 3
	enqueueOutbox(t, pool, records, mustOutboxRow(t, key, payload, now))
	var rowID int64
	if err := pool.QueryRow(ctx, `select id from outbox where issue = $1 and kind = $2`,
		key, record.OutboxKindDispatchStatus).Scan(&rowID); err != nil {
		t.Fatal(err)
	}
	oldOperation := fmt.Sprintf("legion:outbox:%d", rowID)
	recordOwnWriteIn(t, pool, record.OwnWriteAsker{
		Issue: key, ReadingSeq: 3, Status: "todo", Requester: record.RequesterPerson, Person: person, Operation: oldOperation,
	})
	runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if client.writeKey != oldOperation || client.writeReading != 3 || !slices.Equal(client.statuses, []string{"todo"}) {
		t.Fatalf("replay wrote %v under %q at %d, want one Todo under %q at 3",
			client.statuses, client.writeKey, client.writeReading, oldOperation)
	}
	var landed int64
	if err := pool.QueryRow(ctx, `select landed_seq from own_write_askers where issue = $1 and reading_seq = 3 and operation = $2`,
		key, oldOperation).Scan(&landed); err != nil || landed != 4 {
		t.Fatalf("the old operation landed at %d, error %v, want 4", landed, err)
	}
}

type renewedApprovalDispatch struct {
	*approvalStatusDispatch
	newerEvent json.RawMessage
	laterEvent json.RawMessage
}

func (d *renewedApprovalDispatch) EventsAfter(_ context.Context, _ string, seq int64) ([]json.RawMessage, error) {
	var events []json.RawMessage
	if seq < 3 {
		events = append(events, d.events[0])
	}
	if seq < 4 {
		events = append(events, d.newerEvent)
	}
	if seq < 5 && d.laterEvent != nil {
		events = append(events, d.laterEvent)
	}
	return events, nil
}

func TestAPersonsHandoverRequiresTheNamedApprovalOnAnUnstoppedRoot(t *testing.T) {
	t.Parallel()
	const key, spec = "LEGION-208", "the-spec"
	for _, tc := range []struct {
		name            string
		reviewed        string
		seq             int64
		projectedPerson string
	}{
		{name: "a different document", reviewed: "another-document", seq: 3, projectedPerson: "smoke"},
		{name: "a different sequence", reviewed: spec, seq: 2, projectedPerson: "smoke"},
		{name: "a different person on the same document and sequence", reviewed: spec, seq: 3, projectedPerson: "another-reviewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, records := isolatedOutboxPool(t), record.NewStore()
			client := approvalBoard(key, spec, tc.reviewed, "smoke", false)
			client.approval.By.ID = tc.projectedPerson
			write := record.PersonHandoverStatusWrite("todo", "backlog")
			write.ApprovalSeq = tc.seq
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
			runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: "LEGION", log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			if len(client.statuses) != 0 || client.writeKey != "" {
				t.Fatalf("the mismatched approval wrote status %v under key %q", client.statuses, client.writeKey)
			}
		})
	}
}

func TestAPersonsHandoverUsesHistoryWhenTheApprovalProjectionHasNoSequence(t *testing.T) {
	t.Parallel()
	const key, spec, person = "LEGION-208", "the-spec", "smoke"
	for _, tc := range []struct {
		name         string
		newer        bool
		movedVersion bool
		want         string
	}{
		{name: "the approval still stands", want: "todo"},
		{name: "a later approval from the same person", newer: true, want: "backlog"},
		{name: "a different approved version", movedVersion: true, want: "backlog"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, records := isolatedOutboxPool(t), record.NewStore()
			client := approvalBoard(key, spec, spec, person, false)
			client.approval.Seq = 0
			var wire dispatch.Client = client
			if tc.newer {
				client.issue.LastSeq = 4
				wire = &renewedApprovalDispatch{approvalStatusDispatch: client,
					newerEvent: issueEvent(key, 4, "artifact.approved", client.approval.By,
						map[string]any{"artifact_id": spec, "version": 1, "kind": "person"})}
			}
			if tc.movedVersion {
				client.approval.LatestVersion, client.approval.Version = 2, new(2)
			}
			write := record.PersonHandoverStatusWrite("todo", "backlog")
			write.ApprovalSeq = 3
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
			runner := &outbox{pool: pool, records: records, dispatch: wire, dispatchProject: "LEGION", log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatal(err)
			}
			if client.issue.Status != tc.want || (client.writeKey != "") != (tc.want == "todo") {
				t.Fatalf("after handling the approval at 3, status=%q request key=%q, want status %q",
					client.issue.Status, client.writeKey, tc.want)
			}
		})
	}
}

type approvalStatusDispatch struct {
	outboxDispatch
	writeKey     string
	writeReading int64
}

func (d *approvalStatusDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, key string) (dispatch.Issue, error) {
	if key == "" {
		return dispatch.Issue{}, errors.New("the approval write has no request key")
	}
	d.writeKey, d.writeReading = key, issue.LastSeq
	_, err := d.SetStatusAt(ctx, issue, status)
	return d.issue, err
}

// approvalBoard is the Dispatch the approval test reads: the root at backlog after its person's stop,
// that person's approval of reviewed at sequence 3 and, when moved, a later status round trip.
func approvalBoard(key, spec, reviewed, person string, moved bool) *approvalStatusDispatch {
	approval := issueEvent(key, 3, "artifact.approved", dispatch.Actor{Kind: "user", ID: person},
		map[string]any{"artifact_id": reviewed, "version": 1, "kind": "person"})
	board := &approvalStatusDispatch{outboxDispatch: outboxDispatch{
		issue: dispatch.Issue{Key: key, Title: key, Status: "backlog", Rank: "A",
			HandedOver: true, Labels: []string{dispatch.LegionLabel}, PrimaryArtifactID: spec, LastSeq: 3},
		events: []json.RawMessage{approval}, statusApplied: true,
		approval: dispatch.Approval{State: "approved", LatestVersion: 1, Version: new(1), Seq: 3,
			By: dispatch.Actor{Kind: "user", ID: person}},
	}}
	if moved {
		board.issue.LastSeq = 5
		for i, status := range []string{"icebox", "backlog"} {
			board.events = append(board.events, issueEvent(key, int64(4+i), "issue.updated", dispatch.Actor{Kind: "user", ID: person},
				map[string]any{"key": key, "status": status, "changed": []string{"status"}}))
		}
	}
	return board
}

func applyHandoverApproval(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, key, spec, person string) {
	t.Helper()
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: spec, LatestVersion: 2, ApprovedVersion: new(1)})
	}); err != nil {
		t.Fatalf("put the design gate of %s: %v", key, err)
	}
	applyFact(t, pool, "dispatch", "approved", intake.DispatchArtifact{Key: key, ArtifactID: spec, Kind: intake.DispatchArtifactApproved, Version: 2,
		Mark: record.EventMark{Seq: 3, At: time.Now()}, Actor: dispatch.Actor{Kind: "user", ID: person},
		Issue: &dispatch.Issue{Key: key, Project: "LEGION", Title: key, Status: "backlog", Rank: "A", HandedOver: true,
			Labels: []string{dispatch.LegionLabel}, PrimaryArtifactID: spec, LastSeq: 3}}, engine)
}

func TestEveryStatusRowKindHasAStillWantedRule(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	runner := &outbox{pool: pool, records: records, dispatch: &outboxDispatch{}, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	payloads := map[record.StatusRowKind]record.StatusWrite{
		record.OrdinaryStatusRow:       record.OrdinaryStatusWrite("testing", "in_progress", ""),
		record.PersonHandoverStatusRow: record.PersonHandoverStatusWrite("todo", "triage"),
		record.HandOverStatusRow:       record.HandOverStatusWrite("todo", "in_progress", "LEGION-207", 1),
	}
	retryCannotArise := map[record.StatusRowKind]bool{record.HandOverStatusRow: true}
	for _, kind := range record.StatusRowKinds {
		if kind == record.CloseStatusRow {
			continue
		}
		payload, named := payloads[kind]
		if !named {
			payload = record.StatusWrite{Kind: kind, Status: "testing", ObservedStatus: "in_progress"}
		}
		if payload.Kind != kind {
			t.Fatalf("the row built for status row kind %q carries kind %q", kind, payload.Kind)
		}
		rule, err := ruleFor(kind)
		if err != nil {
			t.Fatalf("the rule of status row kind %q = %v, want a rule of its own", kind, err)
		}
		read := dispatch.Issue{Key: "LEGION-208", Status: payload.ObservedStatus, HandedOver: true}
		_, err = rule.stillWanted(context.Background(), runner, record.OutboxRow{Issue: "LEGION-208"}, payload, read)
		switch {
		case retryCannotArise[kind] && err == nil:
			t.Fatalf("the rule of status row kind %q answered its retry, want it to say the retry cannot arise", kind)
		case !retryCannotArise[kind] && err != nil:
			t.Fatalf("the rule of status row kind %q answered %v, want it to answer at all", kind, err)
		}
	}
}

const probeStatusRowKind = record.StatusRowKind("probe")

//nolint:paralleltest // it writes the package variable record.StatusRowKinds, which parallel tests read.
func TestAStatusRowKindWithNoRuleFailsBothPathsWithoutWriting(t *testing.T) {
	listed := record.StatusRowKinds
	record.StatusRowKinds = append(slices.Clone(listed), probeStatusRowKind)
	t.Cleanup(func() { record.StatusRowKinds = listed })
	payload := record.StatusWrite{Kind: probeStatusRowKind, Status: "testing", ObservedStatus: "in_progress"}
	row := mustOutboxRow(t, "LEGION-208", payload, time.Now())
	row.ID = 9
	shown := dispatch.Issue{Key: row.Issue, Status: payload.ObservedStatus, HandedOver: true}
	const named = `status row kind "probe" has no rule`

	for _, tc := range []struct {
		name        string
		refuseFirst bool
		run         func(context.Context, *outbox) error
	}{
		{name: "the first attempt, through execute", run: func(ctx context.Context, runner *outbox) error {
			return runner.execute(ctx, row)
		}},
		{name: "the retry an ISSUE_CHANGED refusal sends the row to", refuseFirst: true,
			run: func(ctx context.Context, runner *outbox) error {
				rule, err := ruleFor(payload.Kind)
				if err != nil {
					return fmt.Errorf("outbox row %d: %w", row.ID, err)
				}
				return runner.writeStatus(ctx, row, payload, rule, shown)
			}},
		{name: "the drop a permanent refusal makes", run: func(ctx context.Context, runner *outbox) error {
			return runner.finishRefused(ctx, row, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CLOSED"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain := outboxDispatch{issue: shown}
			var client dispatch.Client = &plain
			if tc.refuseFirst {
				client = &refusedOnceDispatch{outboxDispatch: plain, reread: shown}
			}
			runner := &outbox{dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			err := tc.run(context.Background(), runner)

			if err == nil || !strings.Contains(err.Error(), named) {
				t.Fatalf("running the probe row = %v, want it failed naming the kind (%s)", err, named)
			}
			if want := fmt.Sprintf("outbox row %d", row.ID); !strings.Contains(err.Error(), want) {
				t.Fatalf("the failure is %v, want it to name the row (%s)", err, want)
			}
			wrote, handedOver := writesOf(client)
			if len(wrote) != 0 || len(handedOver) != 0 {
				t.Fatalf("status writes = %v and hand-overs = %v, want a kind with no rule to reach Dispatch with nothing",
					wrote, handedOver)
			}
		})
	}
}

func writesOf(client dispatch.Client) (statuses, handOvers []string) {
	switch fake := client.(type) {
	case *outboxDispatch:
		return fake.statuses, fake.handOvers
	case *refusedOnceDispatch:
		return fake.statuses, fake.handOvers
	default:
		return nil, nil
	}
}

func TestAStatusRowOfAnUnknownKindFailsNamingItsKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, want string
	}{
		{name: "a row carrying no kind", kind: "", want: `unknown kind ""`},
		{name: "a row of a kind nobody gave a rule", kind: "escalation", want: `unknown kind "escalation"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := record.NewOutboxRow("LEGION-208", record.StatusWrite{Kind: record.StatusRowKind(tc.kind),
				Status: "testing", ObservedStatus: "in_progress"}, time.Now()); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("queueing %s = %v, want it refused naming the kind (%s)", tc.name, err, tc.want)
			}
			client := &outboxDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "in_progress"}}
			runner := &outbox{dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			stored := record.OutboxRow{ID: 7, Kind: record.OutboxKindDispatchStatus, Issue: "LEGION-208",
				Payload: []byte(fmt.Sprintf(`{"kind":%q,"status":"testing","observedStatus":"in_progress"}`, tc.kind))}

			err := runner.execute(context.Background(), stored)

			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("running %s = %v, want it failed naming the kind (%s)", tc.name, err, tc.want)
			}
			if len(client.statuses) != 0 {
				t.Fatalf("status writes = %v, want none: a row whose kind has no rule reaches Dispatch with nothing", client.statuses)
			}
		})
	}
}

func TestAMigratedStatusRowRunsUnderItsOwnRule(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	runner := &outbox{pool: pool, records: records, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	ctx := context.Background()
	rows := []struct {
		name, issue, payload string
		want                 record.StatusRowKind
		wanted               bool
		cannotArise          bool
	}{
		{name: "a person's handover", issue: "LEGION-208", want: record.PersonHandoverStatusRow, wanted: true,
			payload: `{"status":"todo","observedStatus":"triage","personHandover":true}`},
		{name: "a hand-over", issue: "LEGION-210", want: record.HandOverStatusRow, cannotArise: true,
			payload: `{"status":"todo","observedStatus":"in_progress","handOver":true,"handOverTree":"LEGION-200","handOverLinger":3}`},
		{name: "an unmarked write", issue: "LEGION-211", want: record.OrdinaryStatusRow, wanted: true,
			payload: `{"status":"testing","observedStatus":"in_progress"}`},
		{name: "a person's handover of a parked root, which the re-assert arm would also match", issue: "LEGION-215",
			want: record.PersonHandoverStatusRow, wanted: true,
			payload: `{"status":"todo","observedStatus":"backlog","personHandover":true}`},
	}
	for _, row := range rows {
		if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('dispatch_status', $1, $2, 0, now(), '')`, row.issue, row.payload); err != nil {
			t.Fatalf("queue %s in the old shape: %v", row.name, err)
		}
	}
	if _, err := pool.Exec(ctx, migrationSQL(t, 20261102003600)); err != nil {
		t.Fatalf("apply the kind migration: %v", err)
	}

	for _, row := range rows {
		var payload []byte
		if err := pool.QueryRow(ctx, "select payload from outbox where issue = $1", row.issue).Scan(&payload); err != nil {
			t.Fatalf("read %s after the migration: %v", row.name, err)
		}
		stored := record.OutboxRow{Kind: record.OutboxKindDispatchStatus, Issue: row.issue, Payload: payload}
		decoded, err := record.DecodeOutboxPayload(stored)
		if err != nil {
			t.Fatalf("%s does not decode after the migration (%s): %v", row.name, payload, err)
		}
		write := decoded.(record.StatusWrite)
		if write.Kind != row.want {
			t.Fatalf("%s carries kind %q after the migration, want %q", row.name, write.Kind, row.want)
		}
		read := dispatch.Issue{Key: row.issue, Status: write.ObservedStatus, HandedOver: true}
		rule, err := ruleFor(write.Kind)
		if err != nil {
			t.Fatalf("%s has no rule after the migration: %v", row.name, err)
		}
		wanted, err := rule.stillWanted(ctx, runner, stored, write, read)
		switch {
		case row.cannotArise:
			if err == nil {
				t.Fatalf("the rule judging %s answered its retry, want it to say the retry cannot arise", row.name)
			}
		case err != nil:
			t.Fatalf("the rule judging %s answered %v, want the rule of its own kind to answer", row.name, err)
		case wanted != row.wanted:
			t.Fatalf("the rule judging %s says the write is wanted = %v, want %v: a row the ordinary rule would drop is the defect this kind exists for", row.name, wanted, row.wanted)
		}
	}
}

func migrationSQL(t *testing.T, version int) string {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == version {
			return migration.SQL
		}
	}
	t.Fatalf("no embedded migration of version %d", version)
	return ""
}

type refusedOnceDispatch struct {
	outboxDispatch
	reread   dispatch.Issue
	refusals int
	at       int64
}

func (d *refusedOnceDispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	_, err := d.SetStatusAt(ctx, issue, status)
	return d.issue, err
}

func (d *refusedOnceDispatch) SetStatusAt(ctx context.Context, issue dispatch.Issue, status string) (dispatch.Issue, error) {
	if d.refusals == 0 {
		d.refusals, d.issue = 1, d.reread
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: "ISSUE_CHANGED", Message: "issue changed"}
	}
	d.at = issue.LastSeq
	return d.outboxDispatch.SetStatusAt(ctx, issue, status)
}

func controllerNoticesOf(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var notices int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = $1 and issue = $2`,
		string(record.OutboxKindControllerNotice), issue).Scan(&notices); err != nil {
		t.Fatalf("count the controller notices queued for %s: %v", issue, err)
	}
	return notices
}

// An earlier release queued controller notices of kinds this one no longer sends. The lane settles
// each without sending it, so a row left by that release neither waits on a retry nor fails.
func TestAQueuedControllerNoticeOfAKindNoLongerSentIsSettledUnsent(t *testing.T) {
	t.Parallel()
	const settled = "outbox: a queued controller notice of a kind this daemon no longer sends is settled unsent"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	clock := microClock()
	var logs syncBuffer
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: &outboxDispatch{}, log: slog.New(slog.NewJSONHandler(&logs, nil)),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	kinds := []string{"todo", "slot-free", "triage", "parked-decision", "project-paused", "project-resumed", "intake-gave-up",
		"pod-wait-held", "update-stalled", "memory-guard-kill", "production-check-held", "core-obligation-controller"}
	for _, kind := range kinds {
		if _, err := pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, 'LEGION', jsonb_build_object('kind', $2::text), 0, $3, '')`,
			string(record.OutboxKindControllerNotice), kind, clock.Now().Add(-time.Minute)); err != nil {
			t.Fatalf("queue the %s controller notice an earlier release wrote: %v", kind, err)
		}
	}
	runLanes(t, runner, clock)
	runner.wake("LEGION", record.OutboxKindControllerNotice)
	testwait.Eventually(t, "every controller notice of a retired kind settled", func() bool { return controllerNoticesOf(t, pool, "LEGION") == 0 })
	lines := loggedLines(t, logs.String(), settled)
	var logged []string
	for _, line := range lines {
		kind, _ := line["notice_kind"].(string)
		logged = append(logged, kind)
	}
	slices.Sort(logged)
	slices.Sort(kinds)
	if !slices.Equal(logged, kinds) {
		t.Fatalf("logged %q for the kinds %v, want one line for each of %v: %s", settled, logged, kinds, logs.String())
	}
}

func TestOutboxRunSurvivesAFailedClaimAndAFailedFinish(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := &flakyOutboxStore{Store: record.NewStore(), claimFailures: 1, finishFailures: 1}
	clock := microClock()
	client := &blockingDispatch{issue: dispatch.Issue{Key: "LEGION-208", Status: "todo"}}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	runLanes(t, runner, clock)

	row := mustOutboxRow(t, "LEGION-208", record.OrdinaryStatusWrite("in_progress", "todo", ""), clock.Now())
	enqueueOutbox(t, pool, records, row)
	runner.wake(row.Issue, row.Kind)
	testwait.Eventually(t, "the claim failed", func() bool { return records.failedClaims() == 1 })
	if got := client.count(); got != 0 {
		t.Fatalf("status writes after the failed claim = %d, want none", got)
	}

	fireSweep(t, clock)
	testwait.Eventually(t, "the row executed and its finish failed", func() bool { return client.count() == 1 && records.failedFinishes() == 1 })

	fireSweep(t, clock)
	testwait.Eventually(t, "the lane exited with the row under its lapsed run's lease", func() bool { return liveLanes(runner) == 0 })
	if got, remaining := client.count(), outboxRows(t, pool); got != 1 || remaining != 1 {
		t.Fatalf("before the lease lapsed: writes = %d with %d rows left, want one and the leased row", got, remaining)
	}

	clock.advance(outboxLease + time.Second)
	fireSweep(t, clock)
	testwait.Eventually(t, "the row finished after its lease lapsed", func() bool { return outboxRows(t, pool) == 0 })
	if got := client.count(); got != 2 {
		t.Fatalf("status writes = %d, want the first run and the one after the lease lapsed", got)
	}
}

type flakyOutboxStore struct {
	record.Store
	mu             sync.Mutex
	claimFailures  int
	finishFailures int
	claimsFailed   int
	finishesFailed int
}

func (s *flakyOutboxStore) ClaimRow(ctx context.Context, tx pgx.Tx, id int64, now time.Time, leaseFor time.Duration) (record.OutboxRow, bool, error) {
	s.mu.Lock()
	fail := s.claimFailures > 0
	if fail {
		s.claimFailures--
		s.claimsFailed++
	}
	s.mu.Unlock()
	if fail {
		return record.OutboxRow{}, false, errors.New("FATAL: terminating connection due to administrator command (SQLSTATE 57P01)")
	}
	return s.Store.ClaimRow(ctx, tx, id, now, leaseFor)
}

func (s *flakyOutboxStore) FinishOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	if err := s.failFinish(); err != nil {
		return err
	}
	return s.Store.FinishOutbox(ctx, tx, id, leaseToken)
}

func (s *flakyOutboxStore) failedClaims() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.claimsFailed
}

func (s *flakyOutboxStore) FinishLeasedOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	if err := s.failFinish(); err != nil {
		return err
	}
	return s.Store.FinishLeasedOutbox(ctx, tx, id, leaseToken)
}

func (s *flakyOutboxStore) failFinish() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.finishFailures == 0 {
		return nil
	}
	s.finishFailures--
	s.finishesFailed++
	return errors.New("FATAL: terminating connection due to administrator command (SQLSTATE 57P01)")
}

func (s *flakyOutboxStore) failedFinishes() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.finishesFailed
}

func TestOutboxTreeCloseRowEndsTheTreesRootClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleArchitect, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create root claim: %v", err)
	}
	runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "tree_close", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.Generation, Linger: issue.Generation}, time.Now())); err != nil {
		t.Fatalf("stop the root at its tree's close: %v", err)
	}

	if got := machine.Claim().State; got != supervise.StateQueued {
		t.Fatalf("root claim state after the tree's close = %s, want queued", got)
	}
	if releases := runtime.CallsOf("Release"); len(releases) != 1 || releases[0].Released.Claim != token {
		t.Fatalf("releases = %+v, want the root released once", releases)
	}
}

func TestTheWorkflowsTreeCloseIsNotPutToTheOperatorsPredicate(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	until := time.Now().Add(-time.Minute)
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.TreeClosable = (&workflowRuntime{pool: pool, records: records}).treeClosable
	token, err := claim.NewToken("legion", issue.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleArchitect, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create root claim: %v", err)
	}

	operatorClose := machine.Handle(context.Background(), supervise.RequestOperatorClose{Claim: token})
	var refused *supervise.RefusedError
	if !errors.As(operatorClose, &refused) || !strings.Contains(refused.Error(), "closes when its linger expires") {
		t.Fatalf("operator close = %v, want the workflow-tree refusal", operatorClose)
	}
	if got := machine.Claim().State; got != supervise.StateQueued || len(runtime.CallsOf("Release")) != 0 {
		t.Fatalf("a refused operator close left the root claim %s after %d releases, want it queued as it stood and never released", got, len(runtime.CallsOf("Release")))
	}

	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	if err := runner.execute(context.Background(), mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "tree_close", Tree: issue.Tree, Role: claim.RoleArchitect, Generation: issue.Generation, Linger: issue.Generation,
	}, time.Now())); err != nil {
		t.Fatalf("the workflow's tree close: %v", err)
	}
	if got := machine.Claim().State; got != supervise.StateQueued {
		t.Fatalf("root claim state after the workflow's tree close = %s, want queued", got)
	}
	if releases := runtime.CallsOf("Release"); len(releases) != 1 || releases[0].Released.Claim != token {
		t.Fatalf("releases = %+v, want the root released once", releases)
	}
}

func TestAWorkflowTaskIsDroppedAfterItsRetryRewritesTheDelivery(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	ctx := context.Background()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create the implementer claim: %v", err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	runner := &outbox{
		pool: pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		log: quietLogger(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}

	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
		Task: "Continue Workflow. Issue: LEGION-208. Phase: implementing.",
	}, time.Now())); err != nil {
		t.Fatalf("start the implementer on its phase: %v", err)
	}
	generation := machine.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := machine.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T: %v", ev, err)
		}
	}
	testwait.Eventually(t, "the phase's task to be acknowledged", func() bool {
		p := machine.Claim().Pending
		return p != nil && !p.DeliveredAt.IsZero()
	})
	queued := machine.Claim().Pending.ID

	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the foreign turn: %v", err)
	}
	if err := machine.Handle(ctx, supervise.StreamLateRefusal{Claim: token, DeliveryID: queued,
		Error: "Agent is already processing. Use steer() or followUp() to queue messages, or wait for completion."}); err != nil {
		t.Fatalf("refuse the acknowledged prompt: %v", err)
	}
	if taken := machine.Claim().Pending; taken == nil || taken.ID != queued || !taken.ConfirmedAt.IsZero() || !taken.DeliveredAt.IsZero() {
		t.Fatalf("pending delivery after the refusal = %+v, want %s taken back, unconfirmed and unread", taken, queued)
	}

	putOutboxIssue(t, pool, records, record.Issue{
		Key: issue.Key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: issue.Project, Tree: issue.Tree, Title: issue.Title, Phase: phase.Testing, Generation: 1, Status: "testing",
	})
	prompts := len(conn.Prompts())

	endTurn(ctx, t, machine, token)

	if got := machine.Claim().Pending; got != nil {
		t.Fatalf("the finished phase's task is still pending as %+v, want it dropped", got)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
	if got := len(conn.Prompts()) - prompts; got != 0 {
		t.Fatalf("the finished worker was handed its own finished task %d more times, want none", got)
	}
}

func TestOutboxStartWaitingOnThePendingDeliveryIsNotAFailure(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued,
	})
	if err != nil {
		t.Fatalf("create implementer claim: %v", err)
	}
	for _, ev := range []supervise.Event{supervise.RequestSpawn{Claim: token}, supervise.RequestDeliver{Claim: token, Task: "the task it was relaunched with"}} {
		if err := machine.Handle(context.Background(), ev); err != nil {
			t.Fatalf("%T: %v", ev, err)
		}
	}
	var logs bytes.Buffer
	now := time.Now().UTC()
	runner := &outbox{
		dispatchProject: "LEGION",
		pool:            pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		now: func() time.Time { return now }, log: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now },
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Task: "the retry's task", Generation: issue.Generation}, now))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}

	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("logged a failure for a wait:\n%s", logs.String())
	}
	if !strings.Contains(logs.String(), `level=INFO msg="outbox row waits" row=1 kind=supervise`) || !strings.Contains(logs.String(), "a delivery is already pending") {
		t.Errorf("logged no wait line naming the pending delivery:\n%s", logs.String())
	}
	if rows := outboxRows(t, pool); rows != 1 {
		t.Errorf("outbox rows = %d, want the start kept to run again", rows)
	}
	if pending := machine.Claim().Pending; pending == nil || pending.Task != "the task it was relaunched with" {
		t.Errorf("pending %+v, want the claim's own task kept", pending)
	}
}
