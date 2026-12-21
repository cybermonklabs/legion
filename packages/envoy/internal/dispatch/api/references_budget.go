package api

import (
	"cmp"
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// referencesClosureBound is the budget every statement of one GET of an issue's references shares
// (inClosureRead). A read that reaches it answers 503 REFERENCES_TIMEOUT, which the CLI prints as
// references unavailable, rather than holding a connection and a CPU for as long as the read
// takes. The eight-hop walk this read replaced held Dispatch's Cloud SQL instance at full CPU:
// every `dispatch read --issue` and the Artifacts tab ask for it, and Query Insights gave that one
// statement 31,299 s of execution in 20 minutes, 12 times every other statement together.
const referencesClosureBound = 2 * time.Second

// referencesClosureAllowance is the bound one GET of an issue's references runs under
// (inClosureRead): referencesClosureBound on every server the deployment builds, since register
// sets no referencesBound, and whatever a test set otherwise.
func (s *server) referencesClosureAllowance() time.Duration {
	return cmp.Or(s.referencesBound, referencesClosureBound)
}

// inClosureRead runs refs.Closure, getIssueReferences's read, in a read transaction of its own
// whose first statement sets jit off (inJITOffRead), on a context that ends a second past the
// server's bound for the read (referencesClosureAllowance), which it takes once. The read is
// handed that context and the transaction as closureBudget, with that bound, so every statement it
// sends - the out and in statements and each loader that names their nodes - runs under what is
// left of the bound since the read started. One statement_timeout of the whole bound for the
// transaction would not hold the bound: the read sends several statements, whose sum can pass the
// context's deadline with none past the bound, and at that deadline pgx closes the connection
// while the server's statement runs on (its default BuildContextWatcherHandler, as
// outbox/lease.go records). The context, a second past the bound, stays as the last guard, for a
// wait no statement_timeout covers, such as the begin's. The read's start, what is left of the
// bound, and the context's bound are all read on the server's clock (s.clock()), so a test whose
// server runs on a fake that stands still (clocktest.New) names each statement's budget exactly
// and knows that only a statement_timeout can end the read.
//
// JIT is off because compiling the read's statements costs more than running them. Each is index
// probes and sub-plans, and over a large issue the planner's estimate passes jit_inline_above_cost
// and jit_optimize_above_cost (500,000 each, Postgres's defaults). Over c-read-cost's
// shape "a person with 50,000 rows of unrelated history" (50,412 blocks in the issue's documents),
// the out statement was costed at up to 989,065 and the in statement at up to 976,409, and Postgres
// compiled each on every read: JIT took a p50 of 1,328 ms of the out statement's 1,352 ms and
// 1,283 ms of the in statement's 1,308 ms, so the read passed its 2 s bound and answered 503
// REFERENCES_TIMEOUT. Production's database is Cloud SQL, which does
// not support PostgreSQL's LLVM JIT (benchtime.Open says the same), so this setting makes the read
// on any other database what it is in production. The setting starts with refs.ClosureTag, as
// every other statement of the read does, so that pg_stat_activity names it as the read's.
// TestTheIssueReferencesReadRunsWithJITOffAndTheGenericPlan holds the route's read to it on a
// session that starts at jit = on.
func (s *server) inClosureRead(ctx context.Context, who model.Actor, issueKey string) (refs.References, error) {
	bound := s.referencesClosureAllowance()
	started := s.clock().Now()
	ctx, cancel := s.clock().WithTimeout(ctx, bound+time.Second)
	defer cancel()
	var references refs.References
	err := s.inSettingsRead(ctx, closureSettings, func(tx pgx.Tx) error {
		var err error
		references, err = refs.Closure(ctx, closureBudget{tx: tx, clock: s.clock(), started: started, bound: bound}, who, issueKey, s.deps.Origins)
		return err
	})
	return references, err
}

// closureSettings is the one statement inClosureRead's transaction starts with: jit off, and the
// generic plan for every statement of the read after it. It starts with refs.ClosureTag, as every
// other statement of the read does, so that pg_stat_activity names it as the read's, and it sets
// both settings in one statement, so the read sends no more statements than before. Both are the
// transaction's alone (the third argument of set_config), so the session the pool hands back reads
// each as it did before the read.
//
// The generic plan, because the read's statements cost more to plan than their plan saves. The in
// statement holds a probe of graph_nodes_hidden for each kind it names, and the planner plans each
// of those sub-plans for every call: on a database seeded at ten times production's size
// (cmd/dispatch-seed --scale 1), planning it took 12.7 to 14.5 ms, against 2.1 to 2.8 ms to run it
// on a sparse issue, and Postgres never settled on its generic plan there (0 generic plans of 8
// executions), so every read paid that planning again. Under the generic plan the same statement
// plans in 0.10 to 0.13 ms and runs in 2.1 to 2.6 ms, where main's generic plan ran it in 2.5 to
// 3.3 ms; on the issue with the 2nd most 503s' shape it runs in 428 ms against 423 ms for the plan
// made for the values, and the out statement and the loaders read what they read under the plan
// Postgres chose for itself (plan_cache_mode = auto), which for those statements was already the
// generic plan from its sixth execution.
//
// A statement pgx sends under QueryExecModeDescribeExec, as the block loader's read of more than
// blockNodesKeptPlan ids does (refs' blockNodesAddressed), is an unnamed statement, and
// PostgreSQL plans it under plan_cache_mode like any other: under this setting it takes the
// generic plan (an unnamed statement is a cached plan, not a one-shot one, so choose_custom_plan
// reads the setting). The references read sends no such statement: Closure resolves a block node
// only for a refs row whose source kind is block, and no writer stores one, so the read's block
// targets come through the artifact loader.
//
// TestTheIssueReferencesReadRunsWithJITOffAndTheGenericPlan holds the route's read to this
// statement, and to a session that reads jit and plan_cache_mode as it did before the read.
const closureSettings = refs.ClosureTag + "select set_config('jit', 'off', true), set_config('plan_cache_mode', 'force_generic_plan', true)"

// inJITOffRead runs read in a read transaction of its own whose first statement is tag and then
// `set local jit = off` (inSettingsRead): tag is the comment that starts every other statement of
// the read, so that pg_stat_activity names the setting as the read's too, and "" for a read whose
// statements carry none. It serves the reads whose statements cost more to compile than to run,
// each of which says by how much: the references list read (inReferencesListRead), and the
// Referenced by list's page (listReferenceRowsV2), which runs the list read's statement over
// graph_edges; the list's count sets jit off in its own pipeline (refs.ReferencedByCount), and the
// issue references read sets the generic plan beside jit (closureSettings).
func (s *server) inJITOffRead(ctx context.Context, tag string, read func(tx pgx.Tx) error) error {
	return s.inSettingsRead(ctx, tag+"set local jit = off", read)
}

// inSettingsRead runs read in a read transaction of its own, tx, whose first statement is
// settings, the one statement that sets what the read runs under. Each setting it makes is the
// transaction's alone (`set local`, or set_config's third argument), so the session the pool hands
// back reads each as it did before the read. The rollback runs on a context of its own, as the
// near-copy gate's does, bounded by the same readRollbackBound: the read's context can have
// expired exactly when the rollback matters, as inClosureRead's has at its bound, and pgx answers
// a rollback on an expired context by destroying the connection instead of returning it to the
// pool.
func (s *server) inSettingsRead(ctx context.Context, settings string, read func(tx pgx.Tx) error) error {
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer func() {
		rollback, cancelRollback := context.WithTimeout(context.WithoutCancel(ctx), readRollbackBound)
		defer cancelRollback()
		_ = tx.Rollback(rollback)
	}()
	if _, err := tx.Exec(ctx, settings); err != nil {
		return err
	}
	return read(tx)
}

// closureBudget is inClosureRead's transaction tx as its read reads it. Before
// each statement it passes on, it gives that statement what is left of bound, the read's
// allowance (referencesClosureAllowance), since started, the start of the read on clock
// (setStatementBudget), so a statement that waits, on a lock or for the CPU, takes its wait out of
// the time of every statement after it. It answers the budget's refusal in place of a statement it
// does not send.
type closureBudget struct {
	tx      pgx.Tx
	clock   clock.Clock
	started time.Time
	bound   time.Duration
}

func (b closureBudget) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if err := b.spend(ctx); err != nil {
		return nil, err
	}
	return b.tx.Query(ctx, sql, args...)
}

func (b closureBudget) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if err := b.spend(ctx); err != nil {
		return refusedRow{err: err}
	}
	return b.tx.QueryRow(ctx, sql, args...)
}

// spend gives the next statement of the read what is left of the budget's bound since started,
// read on the budget's clock (setStatementBudget).
func (b closureBudget) spend(ctx context.Context) error {
	return setStatementBudget(ctx, b.tx, b.bound-b.clock.Now().Sub(b.started))
}

// refusedRow is the row closureBudget answers for a statement it did not send: its Scan answers
// the refusal.
type refusedRow struct{ err error }

func (r refusedRow) Scan(...any) error { return r.err }

// errClosureBudgetSpent is setStatementBudget's answer when less than a millisecond of the read's
// bound (closureBudget.bound) is left before a statement of inClosureRead's read: the read is at
// its bound, and the route answers it as it answers a statement Postgres cancelled there.
var errClosureBudgetSpent = errors.New("the reference closure's budget has less than 1ms left")

// setStatementBudget gives the next statement of inClosureRead's transaction tx what is left of
// the read's bound (closureBudget.bound), left, so that the statements of the read share the one
// bound rather than each having it whole. It sets statement_timeout for the rest of tx to the whole
// milliseconds of left, rounded down, 1ms at 1 ms left, with
// `select set_config('statement_timeout', $1, true)` after refs.ClosureTag, which starts every
// statement of the read, so that pg_stat_activity names this statement as the read's too. Under
// 1 ms left it sends no statement and answers errClosureBudgetSpent, which closureBoundHit reads
// as the bound, because the timeout rounded down would be 0, and a statement_timeout of 0 turns
// the timeout off.
func setStatementBudget(ctx context.Context, tx pgx.Tx, left time.Duration) error {
	milliseconds := left.Milliseconds()
	if milliseconds < 1 {
		return errClosureBudgetSpent
	}
	_, err := tx.Exec(ctx, refs.ClosureTag+"select set_config('statement_timeout', $1, true)", strconv.FormatInt(milliseconds, 10)+"ms")
	return err
}

// closureBoundHit says whether inClosureRead's read ended at its bound: Postgres cancelled a
// statement at the statement_timeout its budget set (SQLSTATE 57014), the budget had less than a
// millisecond left for the next statement (errClosureBudgetSpent), or the context expired first.
func closureBoundHit(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errClosureBudgetSpent) ||
		store.ReadSQLState(err).Is(pgerrcode.QueryCanceled)
}
