package record

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

// startMidRead commits, behind the first statement a read sends, the pair the run of a retired
// claim's start commits: the claim's new state, and then, in a transaction of its own, the
// delete of the start row that carried it. That is the order the outbox writes them in — the row
// runs through the claim's machine, which persists the state, and the row is finished after that
// (internal/daemon's outbox) — and the two commits land between the statements of the read
// whatever order the read sends them in.
//
// The writes go through a pool of their own, so they are another session's transactions and not
// the read's, and they are not themselves traced.
type startMidRead struct {
	t     *testing.T
	pool  *pgxpool.Pool
	token claim.Token
	row   int64
	sql   string
	fired bool
}

func (r *startMidRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.sql = data.SQL
	return ctx
}

// TraceQueryEnd fires behind the first of the read's two statements, whichever of them the read
// sends first: what this test holds is that neither order of the two can report a claim older
// than the rows beside it.
func (r *startMidRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if r.fired || !strings.Contains(r.sql, "from outbox where kind") && !strings.Contains(r.sql, "from claims c") {
		return
	}
	r.fired = true
	if _, err := r.pool.Exec(ctx, `update claims set state = $2 where token = $1`,
		string(r.token), string(supervise.StateLaunching)); err != nil {
		r.t.Errorf("the start's write of the claim state: %v", err)
	}
	if _, err := r.pool.Exec(ctx, `delete from outbox where id = $1`, r.row); err != nil {
		r.t.Errorf("the start's delete of its own row: %v", err)
	}
}

// RoleRuns reads a role's claim and its queued supervise rows as two statements, and under a
// READ COMMITTED transaction — which every fact handler's is, and this test's with it — a
// writer commits between them. The rows are read first and the claims last, so every claim in
// the answer is at least as new as the rows beside it. Every rule that weighs the two together
// stands on that order, admission's start repair among them (workflow.StartFor, for admit's
// resumeSlottedWorkers and startMidPhaseMembers): a claim read before those rows could report a
// state older than the read that said a row of it was queued, which would read a worker the
// daemon has just started as one nothing is starting. The stop rule weighs the same pair across
// two reads of its own, the owed rows first and RoleClaims after them (admit's
// stopOutlivedStart), and that order is the same order this one holds inside.
//
// The run of a retired claim's own start commits the two halves of that order's one hard case
// after the other: the claim's new state first, the delete of the start row second. A read that
// took the claim before the first commit and the rows after the second would report a retired
// claim with no queued start of it at all — a claim as it stood before its own start ran, beside
// rows as they stood after — for a worker the daemon is at that moment starting again. That pair
// is the witness this test reads for, because it can come back from no other order: a read that
// takes the rows before the delete sees the start, and one that takes them after it takes the
// claim later still, so it sees the state the delete stands for.
//
// This test commits both halves behind the read's own first statement, which is the moment that
// made the pair reachable, and reads that the pair is not what comes back.
func TestRoleRunsNeverReportsARetiredClaimBesideAStartItsOwnRunHasTakenAway(t *testing.T) {
	ctx := context.Background()
	dsn := testpg.Clone(t, "legion_record_test")
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	t.Cleanup(st.Close)

	const issue = "LEGION-208"
	token := claim.Token("legion-legion-legion-208-implementer")
	stopped := supervise.Claim{Token: token, Project: "LEGION", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateRetired, Session: "ses_implementer", SessionFile: "/tmp/implementer.jsonl"}
	if err := st.PutClaim(ctx, stopped); err != nil {
		t.Fatalf("record the stopped claim: %v", err)
	}
	records := NewStore()
	// The start as a re-admission writes it: one row, which brings the retired claim back and
	// carries the phase's task (workflow.StartOrOwe).
	start := SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Task: "Continue. Reason: the tree came back.", ResumeTask: true, NeedsSlot: true}
	var row int64
	inTx(t, st, func(tx pgx.Tx) {
		queued, err := NewOutboxRow(issue, start, time.Now())
		must(t, err)
		must(t, records.Enqueue(ctx, tx, queued))
		must(t, tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue).Scan(&row))
	})

	// The writer's own pool, and the read's, which traces its statements. dsn came from Clone, so
	// PoolBounded already gave both the pool_max_conns LEGION_TEST_PG_DSN names.
	writer, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatalf("open the writer's pool: %v", err)
	}
	t.Cleanup(writer.Close)
	starting := &startMidRead{t: t, pool: writer, token: token, row: row}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse the read's pool configuration: %v", err)
	}
	config.ConnConfig.Tracer = starting
	reader, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the read's pool: %v", err)
	}
	t.Cleanup(reader.Close)

	key := RunKey(token, Issue{Key: issue, Tree: issue, Generation: 1}, claim.RoleImplementer)
	tx, err := reader.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the read's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	runs, err := records.RoleRuns(ctx, tx, []RoleRunKey{key})
	if err != nil {
		t.Fatalf("read the run of %s: %v", token, err)
	}
	if !starting.fired {
		t.Fatal("the start never committed between the read's statements: the test's own premise")
	}

	run := runs[token]
	if run.Claim == nil {
		t.Fatalf("the run of %s carries no claim, want the one the fixture wrote", token)
	}
	var queuedStart bool
	for _, queued := range run.Queued {
		if queued.Request.Op == "start" {
			queuedStart = true
		}
	}
	if run.Claim.State == supervise.StateRetired && !queuedStart {
		t.Fatalf("the run of %s reads retired with no queued start, while the run of its own start was committing: that pair is a claim read before the rows, and a caller weighs the claim against the rows beside it (workflow.StartFor). The claim and the rows must be read in an order that cannot report it (record's RoleRuns)",
			token)
	}
}
