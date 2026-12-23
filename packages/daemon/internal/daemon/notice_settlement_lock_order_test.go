package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

// A generation clear forgets kept decisions before dropping their queued notices. A settlement
// must wait for those decisions before taking its logical key, or the clear and settlement each
// hold the other's next lock. The clear's two writes are separated here only to admit the run
// between them; both are the record operations the generation clear uses in one transaction.
func TestAParkedDecisionSettlementAndGenerationClearUseOneLockOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateSuspended)
	runner := &outbox{log: quietLogger(), pool: pool, records: records, supervisor: sup, project: "legion", now: time.Now}
	at := time.Now().UTC().Truncate(time.Microsecond)
	ref := "dispatch://LEGION-1/spec"
	keepDecision(t, pool, records, "LEGION-1", ref, at)
	notice := record.Notice{Kind: "design-approved", Ref: ref, Version: 3, Actor: "user:alice"}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", notice, at))
	clear, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = clear.Rollback(context.Background()) }()
	if err := records.ForgetKeptDecisions(ctx, clear, "LEGION-1", record.KeptDecisions{
		Decisions: []record.DecisionMark{{Issue: "LEGION-1", Ref: ref, At: at}},
	}, 0); err != nil {
		t.Fatal(err)
	}
	pid := floorRunnerBackend(t, runner)
	settled := make(chan error, 1)
	go func() {
		settled <- runner.endUndeliveredNotice(ctx, row, "LEGION-1", notice, notice, record.OutboxKey(row.ID),
			mustClaimToken(t, "LEGION-1", claim.RoleArchitect), "it stopped with its finished tree")
	}()
	awaitFloorRunnerLock(t, clear, pid, "the settlement's backend to queue behind the clear's decision", settled)
	if err := records.DropOutboxRows(ctx, clear, []int64{row.ID}); err != nil {
		t.Fatalf("the generation clear could not drop the notice while settlement waited on its decision: %v", err)
	}
	want := noticeSettlementLockState(t, clear)
	if err := clear.Commit(ctx); err != nil {
		t.Fatalf("commit the clear: %v", err)
	}
	// The clear deleted this leased row. The settlement must therefore do nothing under its
	// old lease, rather than recreate the decision the clear forgot or a controller copy.
	if err := testwait.Receive(t, "the settlement after the generation clear", settled); !errors.Is(err, record.ErrOutboxLeaseLost) {
		t.Fatalf("settlement after the clear = %v, want its deleted lease refused without a deadlock", err)
	}
	if got := noticeSettlementLockState(t, pool); got != want {
		t.Fatalf("the stale settlement changed the clear's state:\nclear:\n%s\nafter settlement:\n%s", want, got)
	}
}

// noticeSettlementLockState reads the complete settlement records through either the clear's
// transaction or the pool, including every ownership field, queued copy and processed/end mark.
func noticeSettlementLockState(t *testing.T, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) string {
	t.Helper()
	var state string
	if err := db.QueryRow(t.Context(), `select concat_ws(E'\n',
		'parked_decisions: ' || coalesce((select string_agg(to_jsonb(d)::text, E'\n' order by issue, ref) from parked_decisions d), ''),
		'readmitted_approvals: ' || coalesce((select string_agg(to_jsonb(a)::text, E'\n' order by issue) from readmitted_approvals a), ''),
		'claims: ' || coalesce((select string_agg(to_jsonb(c)::text, E'\n' order by token) from claims c), ''),
		'outbox: ' || coalesce((select string_agg(to_jsonb(o)::text, E'\n' order by id) from outbox o), ''),
		'processed_events: ' || coalesce((select string_agg(to_jsonb(e)::text, E'\n' order by source, event_id) from processed_events e), ''))`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

// heldRowWrites is the record store with the first retry or finish of an outbox row (RetryOutbox,
// FinishOutbox) held at its start, once it has closed reached, until let is called: what the
// write's transaction took before it stands, and nothing after it has run.
type heldRowWrites struct {
	record.Store
	reach, release sync.Once
	reached, let   chan struct{}
}

func newHeldRowWrites(records record.Store) *heldRowWrites {
	return &heldRowWrites{Store: records, reached: make(chan struct{}), let: make(chan struct{})}
}

func (s *heldRowWrites) hold() {
	s.reach.Do(func() { close(s.reached) })
	<-s.let
}

func (s *heldRowWrites) letGo() { s.release.Do(func() { close(s.let) }) }

func (s *heldRowWrites) RetryOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string, retry record.OutboxRetry) error {
	s.hold()
	return s.Store.RetryOutbox(ctx, tx, id, leaseToken, retry)
}

func (s *heldRowWrites) FinishOutbox(ctx context.Context, tx pgx.Tx, id int64, leaseToken string) error {
	s.hold()
	return s.Store.FinishOutbox(ctx, tx, id, leaseToken)
}

// The listener takes a catch-up and the record of its notice on the worker lane does not commit,
// so the row owes it, and the row's retry or finish writes it in its own transaction; that write
// updates the row (record.AcceptRoleNotice). A drop of the issue's catch-ups at its architect's
// next ready (record.Store.DropCatchUps) takes the logical key of each catch-up it drops and then
// deletes the row, a leased one that names no kept decision among them. A retry or finish that
// took the row before the key would wait for the key the drop holds while the drop waits for the
// row, and PostgreSQL would end one of the two (SQLSTATE 40P01). Here the write is held just before
// its own write of the row (RetryOutbox, FinishOutbox), the drop starts and waits on a lock the
// write holds, and then the write goes on: both commit, and the worker lane holds the notice once.
func TestAnOwedNoticesWriteAndADropOfItsCatchUpUseOneLockOrder(t *testing.T) {
	t.Parallel()
	for _, write := range []struct {
		name string
		run  func(ctx context.Context, runner *outbox, row record.OutboxRow) error
	}{
		{"the row's retry", func(ctx context.Context, runner *outbox, row record.OutboxRow) error {
			return runner.retry(ctx, row, errors.New("publish notice: listener returned 503 Service Unavailable"))
		}},
		{"the row's finish", func(ctx context.Context, runner *outbox, row record.OutboxRow) error {
			return runner.finish(ctx, row)
		}},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			held := newHeldRowWrites(records)
			t.Cleanup(held.letGo)
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: held, notices: &outboxPublisher{},
				project: "legion", now: time.Now,
				queueWorkerEvent: (&workflowRuntime{records: records, dispatchProject: "LEGION", stateRun: stateTestRun}).queueWorkerEvent}
			notice := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "Catch up on LEGION-1.",
				CatchUp: &record.CatchUp{Generation: 1, Issues: []record.CatchUpIssue{}}}
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", notice, time.Now()))
			refuseWorkerNotices(t, pool, 1)
			topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-1", claim.RoleArchitect))
			if _, err := runner.publishTo(ctx, row, topic, noticeSummary(notice.Kind, row.Issue), notice, notice.PublishKey(row)); err != nil || !owesNotice(runner, row.ID) {
				t.Fatalf("publish the catch-up = %v, notice owed %t; want it taken and its notice owed", err, owesNotice(runner, row.ID))
			}

			wrote := make(chan error, 1)
			go func() { wrote <- write.run(ctx, runner, row) }()
			select {
			case <-held.reached:
			case err := <-wrote:
				t.Fatalf("%s = %v before its own write of the row", write.name, err)
			case <-time.After(testwait.Bounded(t, 30*time.Second, time.Second)):
				t.Fatalf("%s did not reach its own write of the row", write.name)
			}
			drop, err := pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			var pid int32
			if err := drop.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
				_ = drop.Rollback(context.Background())
				t.Fatal(err)
			}
			dropped := make(chan error, 1)
			go func() {
				_, err := records.DropCatchUps(ctx, drop, "LEGION-1")
				if err == nil {
					err = drop.Commit(ctx)
				}
				if err != nil {
					_ = drop.Rollback(context.Background())
				}
				dropped <- err
			}()
			testwait.Eventually(t, "the drop of the catch-ups to wait on a lock the write holds", func() bool {
				select {
				case err := <-dropped:
					t.Fatalf("the drop of the catch-ups = %v before it waited on the write", err)
				default:
				}
				var waiting bool
				if err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and `+lockwaittest.Waiting+`)`, pid).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return waiting
			})
			held.letGo()
			for _, end := range []struct {
				what  string
				ended <-chan error
			}{{write.name, wrote}, {"the drop of the catch-ups", dropped}} {
				if err := testwait.Receive(t, end.what, end.ended); err != nil {
					t.Errorf("%s = %v, want it committed: neither waits on the other's lock in a cycle, which PostgreSQL ends as a deadlock (40P01)", end.what, err)
				}
			}
			if notices := eventsOfKind(workerLane(t, pool), workerevent.Notice); len(notices) != 1 {
				t.Errorf("worker lane notices = %+v, want the catch-up's one", notices)
			}
		})
	}
}
