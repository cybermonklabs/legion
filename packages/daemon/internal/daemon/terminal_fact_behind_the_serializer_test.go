package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A claim's failure that queues on the fact serializer for longer than the boot's budget does not
// stop the daemon: the fact waits its turn and is applied once the serializer is free, as every
// fact of the intake does (intake.HandlerLimitFor gives a message at least ten minutes for the
// same wait). The serializer is a queue behind every fact of the project, so a wait of tens of
// seconds is load and not a fault, and INFRA-3169 measured `pg_advisory_xact_lock` as the
// costliest statement of its window. A live terminal fact the daemon gives up on is sent to
// w.failed, which ends the workflow and with it the daemon: a slow fact would then cost a
// restart, and a restart is what started INFRA-3169.
//
// The test holds the serializer until PostgreSQL shows the fact's transaction waiting for it, an
// ungranted request of the fact lock in the database's pg_locks, and from then a little longer
// than bootTimeout, the bound the boot's replay gives each fact, then frees it. A bound shorter
// than that span fails the fact wherever it is set: a deadline on the context the fact is applied
// on, or a lock_timeout or statement_timeout of the fact's own transaction, which no read of the
// context shows. The test also reads that context: it carries no deadline, so no bound ends the
// wait, however long the queue ahead of it.
func TestALiveTerminalFactQueuedPastTheBootBudgetDoesNotStopTheWorkflow(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	handler := &contextRecordingHandler{}
	w := &workflowRuntime{pool: pool, handlers: []intake.Handler{handler}, log: quietLogger(), failed: make(chan error, 1), limits: replayLimits}
	token, err := claim.NewToken("legion", "LEGION-1001", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	failed := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1001", Issue: "LEGION-1001", Role: claim.RoleTester, Generation: 1,
		State: supervise.StateFailed, Failure: "pane exited", FailureCause: supervise.CauseNeverRegistered, Budgets: supervise.Budgets{LaunchFailures: 3}}

	live, err := pool.BeginTx(context.Background(), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = live.Rollback(context.Background()) }()
	if err := intake.SerializeFacts(context.Background(), live); err != nil {
		t.Fatalf("take the fact lock as a long live fact does: %v", err)
	}

	applied := make(chan struct{})
	go func() {
		defer close(applied)
		w.terminal(failed, supervise.StateFailed)
	}()
	// The fact lock is intake.SerializeFacts' one advisory key, hashtext('legion.apply_fact'),
	// which pg_locks shows as its high 32 bits in classid and its low 32 in objid, with objsubid
	// 1. The database is the test's own (isolatedOutboxPool), so a request of it is the fact's.
	testwait.Eventually(t, "the terminal fact's transaction to wait for the fact lock", func() bool {
		var waiting bool
		if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks
			where locktype = 'advisory' and not granted and objsubid = 1
			and database = (select oid from pg_database where datname = current_database())
			and classid::bigint = (hashtext('legion.apply_fact')::bigint >> 32) & 4294967295
			and objid::bigint = hashtext('legion.apply_fact')::bigint & 4294967295)`).Scan(&waiting); err != nil {
			t.Fatalf("read pg_locks: %v", err)
		}
		return waiting
	})
	time.Sleep(bootTimeout + 5*time.Second)
	if err := live.Rollback(context.Background()); err != nil {
		t.Fatalf("free the fact lock: %v", err)
	}

	held, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 30*time.Second, time.Second))
	defer cancel()
	select {
	case <-applied:
	case <-held.Done():
		t.Fatalf("the terminal fact had not returned %s after the serializer was freed", 30*time.Second)
	}
	select {
	case err := <-w.failed:
		t.Fatalf("a failure fact that waited %s on the serializer stopped the workflow: %v", bootTimeout+5*time.Second, err)
	default:
	}
	want := intake.ClaimFailed{Issue: failed.Issue, Role: failed.Role, Reason: failed.Failure, Cause: failed.FailureCause, Budgets: failed.Budgets, Limits: replayLimits}
	if facts := handler.facts(); len(facts) != 1 || facts[0] != want {
		t.Fatalf("facts applied = %#v, want the one failure once the serializer was free", facts)
	}
	if deadline, hasDeadline := handler.contexts()[0].Deadline(); hasDeadline {
		t.Fatalf("the terminal fact was applied on a context with a deadline (%s): a wait on the serializer longer than that would fail the fact and stop the workflow", deadline.Format(time.RFC3339Nano))
	}
}

// contextRecordingHandler is outboxFactHandler that also keeps the context it applied each fact
// on, in the order it applied them, so a test reads what bounded the fact's transaction.
type contextRecordingHandler struct {
	outboxFactHandler
	applied []context.Context
}

func (h *contextRecordingHandler) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	h.mu.Lock()
	h.applied = append(h.applied, ctx)
	h.mu.Unlock()
	return h.outboxFactHandler.Apply(ctx, tx, fact)
}

func (h *contextRecordingHandler) contexts() []context.Context {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]context.Context(nil), h.applied...)
}
