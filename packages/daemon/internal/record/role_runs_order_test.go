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
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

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

func TestRoleRunsNeverReportsARetiredClaimBesideAStartItsOwnRunHasTakenAway(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testpg.Clone(t, "legion_record_test")
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the cloned database: %v", err)
	}
	t.Cleanup(st.Close)

	const issue = "LEGION-208"
	token := claim.Token("legion-legion-legion-208-implementer")
	stopped := supervise.Claim{Token: token, Project: "LEGION", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateQueued, Session: "ses_implementer", SessionFile: "/tmp/implementer.jsonl"}
	if _, err := st.PutClaim(ctx, stopped); err != nil {
		t.Fatalf("record the stopped claim: %v", err)
	}
	records := NewStore()
	start := SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Generation: 1,
		Phase: phase.Implementing, Task: "Continue. Reason: the tree came back.", ResumeTask: true, NeedsSlot: true}
	var row int64
	inTx(t, st, func(tx pgx.Tx) {
		queued, err := NewOutboxRow(issue, start, time.Now())
		must(t, err)
		must(t, records.Enqueue(ctx, tx, queued))
		must(t, tx.QueryRow(ctx, `select id from outbox where issue = $1 and kind = 'supervise'`, issue).Scan(&row))
	})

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
	if run.Claim.State == supervise.StateQueued && !queuedStart {
		t.Fatalf("the run of %s reads retired with no queued start, while the run of its own start was committing: that pair is a claim read before the rows, and a caller weighs the claim against the rows beside it (workflow.StartFor). The claim and the rows must be read in an order that cannot report it (record's RoleRuns)",
			token)
	}
}
