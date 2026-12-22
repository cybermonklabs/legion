package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
