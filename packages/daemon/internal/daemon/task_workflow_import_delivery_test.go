package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/jackc/pgx/v5"
)

func TestTaskImportWakesTheEarlierWorkerAtItsRetainedDeadline(t *testing.T) {
	t.Parallel()
	const (
		issue   = "LEGION-209"
		waitID  = "waiting-for-builder"
		attempt = "180439df-a631-48c0-be05-cb224e2e17e0"
		team    = "50ddd799-9c34-4996-aee7-6d2a5168b77e"
		binding = "30eee34c-24be-4803-b1b3-c4e997acaa46"
		session = "original-worker-session"
	)
	deadline := time.Now().UTC().Truncate(time.Microsecond)
	pool := isolatedOutboxPool(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `insert into step_starts (issue, task, kind, attempt.place, attempt.starts, claim, run, generation, role, entry, branch, declared_wait)
		values ('LEGION-209', 'build', 'step', 1, 1, 'legion-legion-legion-209-implementer', 'open', 1, 'implementer', 13, 'legion/LEGION-209',
		jsonb_build_object('id', 'waiting-for-builder', 'session', 'original-worker-session', 'waitingOn', 'The earlier builder result',
			'wakeAt', $1::timestamptz, 'declaredAt', $1::timestamptz - interval '1 hour', 'takenEntry', 13, 'takenDelivery', 'earlier-delivery'))`, deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, imported_at)
		values ('LEGION-209', 'LEGION', 'a14636ce-54a0-4696-a656-8022d6d9bc70', 1, '[]',
			'{"runs":[{"declared_wait":{"id":"waiting-for-builder","session":"original-worker-session"}}]}',
		jsonb_build_object('import_id', 'a14636ce-54a0-4696-a656-8022d6d9bc70',
		  'plan', '{"id":"998a471d-b93f-4d7e-a643-1c20c096783b","source":"default","generation":1,"tasks":[{"id":"build","role":"implementer"}]}'::jsonb,
		  'attempts', '[{"id":"180439df-a631-48c0-be05-cb224e2e17e0","task":"build","team_run":"50ddd799-9c34-4996-aee7-6d2a5168b77e","current":true,"launches":[{"number":3,"session":"original-worker-session","binding_id":"30eee34c-24be-4803-b1b3-c4e997acaa46"}]}]'::jsonb,
		  'waits', jsonb_build_array(jsonb_build_object('id', 'waiting-for-builder', 'attempt', '180439df-a631-48c0-be05-cb224e2e17e0',
		    'session', 'original-worker-session', 'waiting_on', 'The earlier builder result', 'wake_at', $1::timestamptz))), $1)`, deadline); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodGet || req.URL.Path != "/api/v2/issues/"+issue+"/runs/"+attempt+"/launches/3" ||
			req.URL.Query().Get("task") != "default/build" || req.Header.Get("X-Dispatch-Task-Session") != session ||
			req.Header.Get("X-Dispatch-Task-Team") != team || req.Header.Get("X-Dispatch-Task-Binding") != binding {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"eligible": true})
	}))
	t.Cleanup(server.Close)
	var got []notify.Message
	now := deadline.Add(-time.Minute)
	runner := &outbox{pool: taskImportGatedOutboxPool(t, pool), records: record.NewStore(), now: func() time.Time { return now }, dispatchProject: "LEGION",
		dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), nil), log: quietLogger(),
		reportSender: func(_ context.Context, msg notify.Message) error {
			got = append(got, msg)
			return nil
		}}
	row := mustOutboxRow(t, issue, record.WaitDue{ID: waitID}, deadline)
	row.ID, row.CreatedAt = 46, deadline.Add(-time.Hour)
	var originalPayload json.RawMessage
	if err := pool.QueryRow(ctx, `select payload from task_workflow_imports where issue = $1`, issue).Scan(&originalPayload); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update task_workflow_imports set payload = payload - 'waits' where issue = $1`, issue); err != nil {
		t.Fatal(err)
	}
	if err := runner.run(ctx, row); err == nil || !strings.Contains(err.Error(), "waiting-for-builder is missing from the imported workflow") || len(got) != 0 {
		t.Fatalf("a retained wait without its converted attempt woke or disappeared: %v, %d wakes", err, len(got))
	}
	if _, err := pool.Exec(ctx, `update task_workflow_imports set payload = $2::jsonb where issue = $1`, issue, originalPayload); err != nil {
		t.Fatal(err)
	}
	if err := runner.run(ctx, row); !errors.Is(err, wait.ErrWaiting) || len(got) != 0 {
		t.Fatalf("a wake before the original deadline returned %v and sent %d messages", err, len(got))
	}
	now = deadline
	var pauseID int64
	if err := pool.QueryRow(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', $1, 'operator', 'keep the earlier session held') returning id`, now).Scan(&pauseID); err != nil {
		t.Fatal(err)
	}
	if err := runner.run(ctx, row); !errors.Is(err, wait.ErrWaiting) || len(got) != 0 {
		t.Fatalf("a wake during the retained project pause returned %v and sent %d messages", err, len(got))
	}
	if _, err := pool.Exec(ctx, `update project_pauses set ended_at = $2, ended_by_kind = 'operator', ended_by_session = ''
		where id = $1`, pauseID, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if err := runner.run(ctx, row); err != nil {
		t.Fatalf("deliver the retained deadline to the original launch: %v", err)
	}
	if len(got) != 1 || got[0].Target != session || got[0].IdempotencyKey != record.OutboxPublishKey(row.ID, row.CreatedAt) ||
		got[0].Text != "The time of your wait waiting-for-builder came.\nYou waited on this: The earlier builder result\nContinue the work as it stands. If you must wait more, declare a new wait." {
		t.Fatalf("the retained deadline delivered %+v, want the original wait, recipient and deduplication identity", got)
	}
	t.Logf("issue %s received original wait %s on launch 3 of %s at the retained deadline %s", issue, waitID, attempt, deadline.Format(time.RFC3339Nano))
	var endCause string
	if err := pool.QueryRow(ctx, `select declared_wait->>'endCause' from step_starts
		where issue = $1 and declared_wait->>'id' = $2`, issue, waitID).Scan(&endCause); err != nil || endCause != "its time came" {
		t.Fatalf("the retained declaration end is %q, error %v", endCause, err)
	}
	if err := runner.run(ctx, row); err != nil || len(got) != 1 {
		t.Fatalf("replaying the completed deadline returned error %v and gave %d wakes", err, len(got))
	}
}

func TestTaskImportKeepsTheOriginalOwedNoticeUntilTheIssueIsImported(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, issue, supervise.StateWorking)
	publisher := &holderPublisher{}
	at := time.Now().UTC().Truncate(time.Microsecond)
	row := mustOutboxRow(t, issue, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "The selected task still owes its pull request."}, at)
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.Enqueue(ctx, tx, row)
	}); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var rowID int64
	var originalTime time.Time
	if err := pool.QueryRow(ctx, `select id, created_at from outbox where issue = $1 and kind = 'notice'`, issue).Scan(&rowID, &originalTime); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		select issue, 'LEGION', 'a14636ce-54a0-4696-a656-8022d6d9bc70', 1, '[]',
		jsonb_build_object('outbox', jsonb_build_array(to_jsonb(o))) from outbox o where id = $1`, rowID); err != nil {
		t.Fatal(err)
	}
	runner := &outbox{pool: taskImportGatedOutboxPool(t, pool), records: records, now: time.Now, dispatchProject: "LEGION", project: "legion", log: quietLogger(),
		notices: publisher, supervisor: sup, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	row.ID = rowID
	if err := runner.waitRetainedTaskNotice(ctx, row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the notice gate returned %v, want an ordinary wait for the import receipt", err)
	}
	unretained := row
	unretained.ID++
	if err := runner.waitRetainedTaskNotice(ctx, unretained); err != nil {
		t.Fatalf("an ordinary notice inherited the retained notice's hold: %v", err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, delivered := publisher.snapshot(); len(delivered) != 0 {
		t.Fatalf("the older notice escaped before the issue import: %+v", delivered)
	}
	if _, present := outboxRowOf(t, pool, rowID); !present {
		t.Fatal("the original notice was discarded while its issue was still importing")
	}
	if _, err := pool.Exec(ctx, `update task_workflow_imports set imported_at = clock_timestamp() where issue = $1`, issue); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update outbox set next_at = clock_timestamp() where id = $1`, rowID); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	_, delivered := publisher.snapshot()
	expectedKey := record.OutboxPublishKey(rowID, originalTime)
	if len(delivered) != 1 || delivered[0].topic != architectTopic(t, issue) || delivered[0].key != expectedKey {
		t.Fatalf("published %+v, want the old notice once on the original architect's topic with key %s", delivered, expectedKey)
	}
	t.Logf("issue %s delivered original owed notice row %d to %s after import", issue, rowID, delivered[0].topic)
	if _, present := outboxRowOf(t, pool, rowID); present {
		t.Fatal("the accepted original notice remains queued")
	}
}

func taskImportGatedOutboxPool(t *testing.T, source *store.Pool) *store.Pool {
	t.Helper()
	gated, err := store.OpenGated(t.Context(), source.Config().ConnString(), pg.Gate{Project: "LEGION"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gated.Close)
	if _, err := gated.PG().TakeEpoch(t.Context()); err != nil {
		t.Fatal(err)
	}
	return gated.Pool()
}
